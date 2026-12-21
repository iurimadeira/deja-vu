package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vshulcz/deja-vu/internal/index"
	"github.com/vshulcz/deja-vu/internal/search"
)

var sshRunner = func(ctx context.Context, host, script string, stdin io.Reader, stdout io.Writer) (stderr string, err error) {
	cmd := exec.CommandContext(ctx, "ssh", "-T", host, "sh -c "+shellQuote(remoteShell)+" "+shellQuote(script))
	var errBuf bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, &errBuf
	err = cmd.Run()
	return strings.TrimSpace(errBuf.String()), err
}

// The login profile runs away from the data stream, which the script reads
// on fd 4 and writes on fd 3.
const remoteShell = `exec 3>&1 4<&0 >&2 </dev/null; exec sh -lc "$0"`

const remoteDeja = `deja_cmd() { if command -v ai-account-router >/dev/null 2>&1; then ai-account-router deja "$@"; else d=$(command -v deja || echo "$HOME/.local/bin/deja"); "$d" "$@"; fi; }; `

const remoteTmp = `deja_tmp=$(mktemp -d) || exit 1; trap 'rm -rf "$deja_tmp"' EXIT; trap 'exit 1' HUP INT TERM PIPE; `

func runSyncSSH(dir string, args []string) error {
	host := ""
	pull, full := false, false
	for _, a := range args {
		switch a {
		case "--pull":
			pull = true
		case "--full":
			full = true
		default:
			if strings.HasPrefix(a, "-") {
				return fmt.Errorf("sync ssh: unknown flag %s", a)
			}
			if host != "" {
				return fmt.Errorf("sync ssh takes one host")
			}
			host = a
		}
	}
	if host == "" {
		return fmt.Errorf("sync ssh needs a host (an ssh alias or user@host)")
	}
	if pull {
		return syncSSHPull(dir, host, full)
	}
	return syncSSHPush(dir, host, full)
}

func syncSSHPush(dir, host string, full bool) error {
	if err := index.EnsureForSearch(dir, search.Options{All: true}, false, os.Stderr); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "deja-sync-")
	if err != nil {
		return err
	}
	ctx, release := removeOnSignal(tmp)
	defer release()
	var commit func() error
	var n int
	if full {
		n, err = index.ExportFull(dir, tmp)
		commit = func() error { return nil }
	} else {
		n, commit, err = index.ExportDeferred(dir, tmp)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stdout, "deja: exported %d records\n", n)
	if n == 0 {
		fmt.Fprintln(os.Stdout, "deja: nothing new to push")
		return nil
	}
	batches, err := filepath.Glob(filepath.Join(tmp, "*.jsonl"))
	if err != nil || len(batches) == 0 {
		return fmt.Errorf("no batches produced")
	}
	pr, pw := io.Pipe()
	sent := make(chan struct{})
	go func() {
		_ = pw.CloseWithError(writeTarGz(pw, batches))
		close(sent)
	}()
	out, err := sshRunner(ctx, host, remoteDeja+remoteTmp+`tar -xzf - -C "$deja_tmp" <&4 || exit 1; deja_cmd sync import "$deja_tmp"`, pr, nil)
	_ = pr.Close()
	<-sent
	if err != nil {
		return fmt.Errorf("remote import: %v: %s", err, out)
	}
	if err := commit(); err != nil {
		return fmt.Errorf("delivered, but recording watermarks failed (next push may resend; harmless — import dedupes): %w", err)
	}
	if out != "" {
		fmt.Fprintf(os.Stdout, "%s: %s\n", host, out)
	}
	return nil
}

func syncSSHPull(dir, host string, full bool) error {
	tmp, err := os.MkdirTemp("", "deja-sync-")
	if err != nil {
		return err
	}
	ctx, release := removeOnSignal(tmp)
	defer release()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	exportCmd := "sync export"
	if full {
		exportCmd += " --full"
	}
	pr, pw := io.Pipe()
	received := make(chan error, 1)
	go func() {
		err := untarJSONL(pr, tmp)
		if err != nil {
			cancel()
		}
		_ = pr.CloseWithError(err)
		received <- err
	}()
	out, err := sshRunner(ctx, host, remoteDeja+remoteTmp+`deja_cmd `+exportCmd+` "$deja_tmp" || exit 1; COPYFILE_DISABLE=1 tar -czf - -C "$deja_tmp" . >&3`, nil, pw)
	_ = pw.Close()
	recvErr := <-received
	cutShort := errors.Is(recvErr, io.EOF) || errors.Is(recvErr, io.ErrUnexpectedEOF)
	if recvErr != nil && (err == nil || !cutShort) {
		err = recvErr
	}
	if err != nil && !strings.Contains(out, "deja: exported ") {
		return fmt.Errorf("remote export: %v: %s", err, out)
	}
	if out != "" {
		fmt.Fprintf(os.Stdout, "%s: %s\n", host, out)
	}
	if strings.Contains(out, "exported 0 records") {
		fmt.Fprintln(os.Stdout, "deja: nothing new to pull")
		return nil
	}
	if err != nil {
		return fmt.Errorf("transfer: %w — the remote already advanced its watermark for this batch; recover it with `deja sync ssh %s --pull --full`", err, host)
	}
	n, err := index.Import(dir, tmp)
	if err != nil {
		return fmt.Errorf("%w — the remote already advanced its watermark for this batch; recover it with `deja sync ssh %s --pull --full`", err, host)
	}
	fmt.Fprintf(os.Stdout, "deja: imported %d records\n", n)
	return nil
}

func removeOnSignal(dir string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	// Held from the signal until exit, so the run cannot return and end the
	// process while the removal is still going.
	var cleaning sync.Mutex
	go func() {
		select {
		case <-sig:
			cleaning.Lock()
			cancel()
			// An export may still be writing into dir. After the rename its
			// next create fails, so the removal cannot lose the race.
			if gone := dir + ".gone"; os.Rename(dir, gone) == nil {
				os.RemoveAll(gone)
			}
			os.RemoveAll(dir)
			os.Exit(1)
		case <-done:
		}
	}()
	return ctx, func() {
		cleaning.Lock()
		defer cleaning.Unlock()
		cancel()
		os.RemoveAll(dir)
		signal.Stop(sig)
		close(done)
	}
}

func writeTarGz(w io.Writer, files []string) error {
	zw := gzip.NewWriter(w)
	tw := tar.NewWriter(zw)
	for _, path := range files {
		if err := addTarFile(tw, path); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return zw.Close()
}

func addTarFile(tw *tar.Writer, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	// The header keeps whole seconds and would round up, which makes GNU tar
	// warn about a time stamp in the future.
	h := &tar.Header{Typeflag: tar.TypeReg, Name: filepath.Base(path), Mode: 0o600, Size: st.Size(), ModTime: st.ModTime().Truncate(time.Second)}
	if err := tw.WriteHeader(h); err != nil {
		return err
	}
	_, err = io.Copy(tw, f)
	return err
}

func untarJSONL(r io.Reader, dir string) error {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	// bsdtar pads its last block with zeros after the gzip trailer.
	zr.Multistream(false)
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name := filepath.Base(h.Name)
		if h.Typeflag != tar.TypeReg || !strings.HasSuffix(name, ".jsonl") || !filepath.IsLocal(name) {
			continue
		}
		if err := writeEntry(filepath.Join(dir, name), tr); err != nil {
			return err
		}
	}
	// Read to the gzip trailer so its checksum is verified.
	if _, err := io.Copy(io.Discard, zr); err != nil {
		return err
	}
	_, err = io.Copy(io.Discard, r)
	return err
}

func writeEntry(path string, r io.Reader) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func exportBatches(dir, out string, full bool) (int, error) {
	if full {
		return index.ExportFull(dir, out)
	}
	return index.Export(dir, out)
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}
