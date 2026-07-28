package index

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vshulcz/deja-vu/internal/model"
)

func TestCanonicalProjectIDSurvivesIndexRetrievalAndSync(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "index.db")
	tmp := filepath.Join(base, "build")
	if err := os.MkdirAll(filepath.Join(tmp, "buckets"), 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(-time.Hour)
	rightID := "git:github.com/acme/right"
	sessions := []model.Session{
		{ID: "right", Harness: "codex", Project: "app", ProjectID: rightID, Updated: now, Messages: []model.Message{{Role: "user", Text: "quetzalcoatl migration decision", Time: now}}},
		{ID: "wrong", Harness: "claude", Project: "app", ProjectID: "git:github.com/other/wrong", Updated: now.Add(time.Minute), Messages: []model.Message{{Role: "user", Text: "quetzalcoatl wrong decision", Time: now.Add(time.Minute)}}},
		{ID: "legacy", Harness: "claude", Project: "app", Updated: now.Add(2 * time.Minute), Messages: []model.Message{{Role: "user", Text: "quetzalcoatl legacy decision", Time: now.Add(2 * time.Minute)}}},
	}
	if err := writeSessions(tmp, dir, sessions, map[string]FileState{}, ""); err != nil {
		t.Fatal(err)
	}
	recent, err := RecentProjectID(dir, rightID, 10)
	if err != nil || len(recent) != 1 || recent[0].ID != "right" {
		t.Fatalf("recent = %#v, %v", recent, err)
	}
	relevant, _, err := ProjectRelevantID(dir, rightID, []string{"quetzalcoatl", "migration"}, 8)
	if err != nil || len(relevant) != 1 || relevant[0].ID != "right" {
		t.Fatalf("relevant = %#v, %v", relevant, err)
	}

	out := filepath.Join(base, "export")
	if n, err := ExportFull(dir, out); err != nil || n != 3 {
		t.Fatalf("export = %d, %v", n, err)
	}
	files, _ := filepath.Glob(filepath.Join(out, "*.jsonl"))
	var batches strings.Builder
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		batches.Write(b)
	}
	if !strings.Contains(batches.String(), `"project_id":"`+rightID+`"`) {
		t.Fatalf("sync batches = %q", batches.String())
	}
	importedDir := filepath.Join(base, "imported.db")
	if n, err := Import(importedDir, out); err != nil || n != 3 {
		t.Fatalf("import = %d, %v", n, err)
	}
	m, err := readManifest(importedDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Sessions["codex:"+ImportedSessionID("codex", "right")].ProjectID; got != rightID {
		t.Fatalf("imported ProjectID = %q", got)
	}
}

func TestIncrementalCodexAppendPreservesCanonicalProjectID(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/acme/repo.git"}} {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	codexRoot := filepath.Join(root, "codex")
	rollout := filepath.Join(codexRoot, "sessions", "2026", "01", "01", "rollout-test.jsonl")
	if err := os.MkdirAll(filepath.Dir(rollout), 0o700); err != nil {
		t.Fatal(err)
	}
	cwd, _ := json.Marshal(repo)
	first := `{"type":"session_meta","timestamp":"2026-01-01T00:00:00Z","payload":{"session_id":"session","cwd":` + string(cwd) + `}}` + "\n" +
		`{"type":"message","timestamp":"2026-01-01T00:01:00Z","payload":{"role":"user","content":"first message"}}` + "\n"
	if err := os.WriteFile(rollout, []byte(first), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEJA_CODEX_ROOT", codexRoot)
	dir := filepath.Join(root, "incremental.db")
	if err := Ensure(dir, "codex", false, nil); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(rollout, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(`{"type":"message","timestamp":"2026-01-01T00:02:00Z","payload":{"role":"assistant","content":"second message"}}` + "\n")
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := Ensure(dir, "codex", false, nil); err != nil {
		t.Fatal(err)
	}
	m, err := readManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Sessions["codex:session"].ProjectID; got != "git:github.com/acme/repo" {
		t.Fatalf("incremental ProjectID = %q", got)
	}
}
