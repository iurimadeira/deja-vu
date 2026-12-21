package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vshulcz/deja-vu/internal/index"
	"github.com/vshulcz/deja-vu/internal/search"
)

func setupLocalIndex(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	claudeRoot := filepath.Join(tmp, "claude")
	proj := filepath.Join(claudeRoot, "-tmp-sshsync")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	data := `{"type":"user","sessionId":"ssh1","timestamp":"2026-01-02T03:04:05Z","message":{"role":"user","content":"sshneedle question"}}` + "\n"
	if err := os.WriteFile(filepath.Join(proj, "ssh1.jsonl"), []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEJA_CLAUDE_ROOT", claudeRoot)
	t.Setenv("DEJA_CODEX_ROOT", filepath.Join(tmp, "codex"))
	t.Setenv("DEJA_OPENCODE_DB", filepath.Join(tmp, "opencode.db"))
	t.Setenv("DEJA_INDEX_DIR", filepath.Join(tmp, "index.db"))
	return tmp
}

func pulledArchive(t *testing.T) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "deja-sync-remote-1.jsonl")
	rec, err := json.Marshal(index.SyncRecord{Harness: "claude", SessionID: "remote-ssh", Project: "otherbox", Role: "user", Text: "pullneedle from remote", Time: time.Date(2026, 1, 3, 4, 5, 6, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(rec, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := writeTarGz(&b, []string{path}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestSyncSSHPullFullAndTransferFailure(t *testing.T) {
	setupLocalIndex(t)
	old := sshRunner
	defer func() { sshRunner = old }()
	var script string
	sshRunner = func(_ context.Context, _, s string, _ io.Reader, stdout io.Writer) (string, error) {
		script = s
		archive := pulledArchive(t)
		_, _ = stdout.Write(archive[:len(archive)/2])
		return "deja: exported 1 records\nclient_loop: send disconnect: Broken pipe", errors.New("exit status 255")
	}
	err := runSyncSSH(index.DefaultDir(), []string{"minihost", "--pull", "--full"})
	if err == nil || !strings.Contains(err.Error(), "exit status 255") || !strings.Contains(err.Error(), "deja sync ssh minihost --pull --full") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(script, "sync export --full") {
		t.Fatalf("export script = %q", script)
	}
	if !strings.Contains(script, "command -v ai-account-router") || !strings.Contains(script, "ai-account-router deja") {
		t.Fatalf("export bypasses account router: %q", script)
	}
}

func TestSyncSSHPush(t *testing.T) {
	setupLocalIndex(t)
	var calls int
	var script string
	got := t.TempDir()
	old := sshRunner
	defer func() { sshRunner = old }()
	sshRunner = func(_ context.Context, _, s string, stdin io.Reader, _ io.Writer) (string, error) {
		calls++
		script = s
		return "deja: imported 1 records", untarJSONL(stdin, got)
	}
	if err := runSyncSSH(index.DefaultDir(), []string{"minihost"}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want one ssh run", calls)
	}
	if !strings.Contains(script, "sync import") {
		t.Fatalf("bad remote import script: %q", script)
	}
	if !strings.Contains(script, "command -v ai-account-router") || !strings.Contains(script, "ai-account-router deja") {
		t.Fatalf("remote import bypasses account router: %q", script)
	}
	batches, err := filepath.Glob(filepath.Join(got, "*.jsonl"))
	if err != nil || len(batches) == 0 {
		t.Fatalf("no batches streamed: %v %v", batches, err)
	}
	data, err := os.ReadFile(batches[0])
	if err != nil || !strings.Contains(string(data), "sshneedle") {
		t.Fatalf("streamed batch = %q, err = %v", data, err)
	}
}

func TestSyncSSHPushNothingNew(t *testing.T) {
	setupLocalIndex(t)
	old := sshRunner
	defer func() { sshRunner = old }()
	sshRunner = func(_ context.Context, _, _ string, stdin io.Reader, _ io.Writer) (string, error) {
		_, err := io.Copy(io.Discard, stdin)
		return "deja: imported 1 records", err
	}
	if err := runSyncSSH(index.DefaultDir(), []string{"minihost"}); err != nil {
		t.Fatal(err)
	}
	var calls int
	sshRunner = func(context.Context, string, string, io.Reader, io.Writer) (string, error) {
		calls++
		return "", nil
	}
	if err := runSyncSSH(index.DefaultDir(), []string{"minihost"}); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("expected no remote calls on empty export, got %d", calls)
	}
}

func TestSyncSSHPull(t *testing.T) {
	setupLocalIndex(t)
	old := sshRunner
	defer func() { sshRunner = old }()
	sshRunner = func(_ context.Context, _, _ string, _ io.Reader, stdout io.Writer) (string, error) {
		_, err := stdout.Write(pulledArchive(t))
		return "deja: exported 1 records", err
	}
	if err := runSyncSSH(index.DefaultDir(), []string{"minihost", "--pull"}); err != nil {
		t.Fatal(err)
	}
	ss, err := index.Search(os.Getenv("DEJA_INDEX_DIR"), search.Options{Query: "pullneedle", All: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(ss) != 1 || !strings.HasPrefix(ss[0].Project, "imported:") {
		t.Fatalf("pulled session not searchable: %#v", ss)
	}
}

func TestUntarJSONLKeepsOnlyRegularJSONLFiles(t *testing.T) {
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	tw := tar.NewWriter(zw)
	for _, h := range []tar.Header{
		{Typeflag: tar.TypeReg, Name: "../escape.jsonl", Size: 1},
		{Typeflag: tar.TypeReg, Name: "nested/dir/ok.jsonl", Size: 1},
		{Typeflag: tar.TypeReg, Name: "notes.txt", Size: 1},
		{Typeflag: tar.TypeSymlink, Name: "link.jsonl", Linkname: "/etc/passwd"},
		{Typeflag: tar.TypeDir, Name: "sub.jsonl/"},
	} {
		h.Mode = 0o644
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := tw.Write([]byte("x")); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	// bsdtar pads its last block with zeros after the gzip trailer.
	b.Write(make([]byte, 1024))
	parent := t.TempDir()
	dir := filepath.Join(parent, "in")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := untarJSONL(&b, dir); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(parent); err != nil || len(entries) != 1 {
		t.Fatalf("wrote outside the target dir: %v %v", entries, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		if !e.Type().IsRegular() {
			t.Fatalf("%s is not a regular file", e.Name())
		}
		got = append(got, e.Name())
	}
	if strings.Join(got, " ") != "escape.jsonl ok.jsonl" {
		t.Fatalf("extracted %v, want only the regular .jsonl entries under their base names", got)
	}
}

func TestSyncSSHBadArgs(t *testing.T) {
	if err := runSyncSSH(index.DefaultDir(), nil); err == nil {
		t.Fatal("expected error for missing host")
	}
	if err := runSyncSSH(index.DefaultDir(), []string{"--evil"}); err == nil {
		t.Fatal("expected error for flag-looking host")
	}
	if err := runSyncSSH(index.DefaultDir(), []string{"a", "b"}); err == nil {
		t.Fatal("expected error for two hosts")
	}
}

func TestRunSyncExportImport(t *testing.T) {
	setupLocalIndex(t)
	out := filepath.Join(t.TempDir(), "export")
	if err := runSync(index.DefaultDir(), []string{"export", "--full", out}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("expected exported batch")
	}
	importDir := filepath.Join(t.TempDir(), "import.db")
	t.Setenv("DEJA_INDEX_DIR", importDir)
	if err := runSync(index.DefaultDir(), []string{"import", out}); err != nil {
		t.Fatal(err)
	}
	ss, err := index.Search(importDir, search.Options{Query: "sshneedle", All: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(ss) != 1 {
		t.Fatalf("imported sessions = %#v", ss)
	}
}
