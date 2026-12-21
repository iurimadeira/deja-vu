package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/vshulcz/deja-vu/internal/index"
	"github.com/vshulcz/deja-vu/internal/search"
)

type fakeRemote struct {
	root, bin, tmp, localTmp, received string
}

func newFakeRemote(t *testing.T) fakeRemote {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake ssh client is a POSIX shell script")
	}
	setupLocalIndex(t)
	root := t.TempDir()
	r := fakeRemote{
		root:     root,
		bin:      filepath.Join(root, "remote-bin"),
		tmp:      filepath.Join(root, "remote-tmp"),
		localTmp: filepath.Join(root, "local-tmp"),
		received: filepath.Join(root, "received"),
	}
	home := filepath.Join(root, "remote-home")
	localBin := filepath.Join(root, "local-bin")
	for _, d := range []string{r.bin, r.tmp, r.localTmp, r.received, home, localBin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	rec, err := json.Marshal(index.SyncRecord{Harness: "claude", SessionID: "remote-ssh", Project: "otherbox", Role: "user", Text: "pullneedle from remote", Time: time.Date(2026, 1, 3, 4, 5, 6, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "export.jsonl"), string(rec)+"\n", 0o644)

	q := shellQuote
	writeFile(t, filepath.Join(localBin, "ssh"), fmt.Sprintf(`#!/bin/sh
while [ "${1#-}" != "$1" ]; do shift; done
shift
exec env -i HOME=%s TMPDIR=%s PATH=%s:/usr/bin:/bin sh -c "$*"
`, q(home), q(r.tmp), q(r.bin)), 0o755)
	// A login shell may reorder PATH, as macOS path_helper does.
	writeFile(t, filepath.Join(home, ".profile"), fmt.Sprintf("PATH=%s:$PATH; export PATH\n", q(r.bin)), 0o644)
	writeFile(t, filepath.Join(r.bin, "deja"), fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
"sync export")
	shift 2
	[ "$1" = --full ] && shift
	if [ -e %[1]s/fail-export ]; then echo "deja: export failed" >&2; exit 3; fi
	cp %[1]s/export.jsonl "$1/deja-sync-remote-1.jsonl" && echo "deja: exported 1 records" ;;
"sync import")
	n=0
	for f in "$3"/*.jsonl; do cp "$f" %[1]s/received/ && n=$((n+1)); done
	echo "deja: imported $n records" ;;
*) exit 2 ;;
esac
`, q(root)), 0o755)

	t.Setenv("PATH", localBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMPDIR", r.localTmp)
	return r
}

func writeFile(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

func (r fakeRemote) fail(t *testing.T, what string) {
	t.Helper()
	writeFile(t, filepath.Join(r.root, "fail-"+what), "", 0o644)
	if what == "transfer" {
		writeFile(t, filepath.Join(r.bin, "tar"), "#!/bin/sh\necho 'tar: unexpected EOF' >&2\nexit 2\n", 0o755)
	}
}

func (r fakeRemote) heal(t *testing.T, what string) {
	t.Helper()
	for _, p := range []string{filepath.Join(r.root, "fail-"+what), filepath.Join(r.bin, "tar")} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}

func (r fakeRemote) appendProfile(t *testing.T, line string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(r.root, "remote-home", ".profile"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}

func (r fakeRemote) assertNoTempDirs(t *testing.T) {
	t.Helper()
	for side, dir := range map[string]string{"remote": r.tmp, "local": r.localTmp} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) > 0 {
			names := make([]string, len(entries))
			for i, e := range entries {
				names[i] = e.Name()
			}
			t.Fatalf("%s temp dir left behind: %v", side, names)
		}
	}
}

func (r fakeRemote) receivedText(t *testing.T) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(r.received, "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(data)
	}
	return b.String()
}

func TestSyncSSHPullOverSSHLeavesNoTempDir(t *testing.T) {
	r := newFakeRemote(t)
	if err := runSyncSSH(index.DefaultDir(), []string{"fakehost", "--pull"}); err != nil {
		t.Fatal(err)
	}
	ss, err := index.Search(index.DefaultDir(), search.Options{Query: "pullneedle", All: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(ss) != 1 || !strings.HasPrefix(ss[0].Project, "imported:") {
		t.Fatalf("pulled session not searchable: %#v", ss)
	}
	r.assertNoTempDirs(t)
}

func TestSyncSSHPullExportFailureLeavesNoTempDir(t *testing.T) {
	r := newFakeRemote(t)
	r.fail(t, "export")
	err := runSyncSSH(index.DefaultDir(), []string{"fakehost", "--pull"})
	if err == nil || !strings.Contains(err.Error(), "remote export") {
		t.Fatalf("err = %v, want a remote export error", err)
	}
	r.assertNoTempDirs(t)
}

func TestSyncSSHPushOverSSHLeavesNoTempDir(t *testing.T) {
	r := newFakeRemote(t)
	if err := runSyncSSH(index.DefaultDir(), []string{"fakehost"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.receivedText(t), "sshneedle") {
		t.Fatal("remote did not import the pushed records")
	}
	r.assertNoTempDirs(t)
}

func TestSyncSSHPushTransferFailureLeavesNoTempDir(t *testing.T) {
	r := newFakeRemote(t)
	r.fail(t, "transfer")
	if err := runSyncSSH(index.DefaultDir(), []string{"fakehost"}); err == nil {
		t.Fatal("push succeeded although the transfer failed")
	}
	r.assertNoTempDirs(t)
	if r.receivedText(t) != "" {
		t.Fatal("remote imported records from a failed transfer")
	}

	r.heal(t, "transfer")
	if err := runSyncSSH(index.DefaultDir(), []string{"fakehost"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.receivedText(t), "sshneedle") {
		t.Fatal("records from the failed push were not resent")
	}
	r.assertNoTempDirs(t)
}

func TestSyncSSHKeepsLoginProfileAwayFromTheStream(t *testing.T) {
	r := newFakeRemote(t)
	r.appendProfile(t, "echo welcome; head -c 1 >/dev/null")
	if err := runSyncSSH(index.DefaultDir(), []string{"fakehost"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.receivedText(t), "sshneedle") {
		t.Fatal("remote did not import the pushed records")
	}
	if err := runSyncSSH(index.DefaultDir(), []string{"fakehost", "--pull"}); err != nil {
		t.Fatal(err)
	}
	ss, err := index.Search(index.DefaultDir(), search.Options{Query: "pullneedle", All: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(ss) != 1 {
		t.Fatalf("pulled session not searchable: %#v", ss)
	}
	r.assertNoTempDirs(t)
}
