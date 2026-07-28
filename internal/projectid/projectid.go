package projectid

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type Identity struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Source string `json:"source"`
}

func Resolve(path string) (Identity, error) {
	if strings.TrimSpace(path) == "" {
		return Identity{}, fmt.Errorf("path required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return Identity{}, err
	}
	abs = filepath.Clean(abs)
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	abs = localWorktree(abs)
	root := strings.TrimSpace(gitOutput(abs, "rev-parse", "--show-toplevel"))
	labelPath := abs
	if root != "" {
		labelPath = root
		if remote, ok := normalizeRemote(gitOutput(abs, "config", "--get", "remote.origin.url")); ok {
			return Identity{ID: "git:" + remote, Label: filepath.Base(remote), Source: "origin"}, nil
		}
		if oid := strings.TrimSpace(gitOutput(abs, "rev-list", "--max-parents=0", "HEAD")); oid != "" {
			return Identity{ID: "git-root:" + oid, Label: filepath.Base(root), Source: "root"}, nil
		}
	}
	h := sha256.Sum256([]byte(abs))
	return Identity{ID: fmt.Sprintf("path:%x", h), Label: filepath.Base(labelPath), Source: "path"}, nil
}

func Token(token, label string) Identity {
	h := sha256.Sum256([]byte(token))
	return Identity{ID: fmt.Sprintf("path:%x", h), Label: label, Source: "token"}
}

func gitOutput(dir string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func normalizeRemote(remote string) (string, bool) {
	remote = strings.TrimSpace(remote)
	if remote == "" {
		return "", false
	}
	if !strings.Contains(remote, "://") {
		if at := strings.LastIndex(remote, "@"); at >= 0 {
			if colon := strings.Index(remote[at:], ":"); colon >= 0 {
				host := remote[at+1 : at+colon]
				path := remote[at+colon+1:]
				return normalizedHostPath(host, path)
			}
		}
		return "", false
	}
	u, err := url.Parse(remote)
	if err != nil || u.Hostname() == "" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port != "" && !((u.Scheme == "ssh" && port == "22") || (u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443")) {
		host += ":" + port
	}
	return normalizedHostPath(host, u.Path)
}

func normalizedHostPath(host, path string) (string, bool) {
	host = strings.ToLower(strings.TrimSpace(host))
	path = strings.Trim(strings.TrimSpace(path), "/")
	path = strings.TrimSuffix(path, ".git")
	if host == "" || path == "" {
		return "", false
	}
	if host == "github.com" {
		path = strings.ToLower(path)
	}
	return host + "/" + path, true
}

func localWorktree(path string) string {
	slash := filepath.ToSlash(path)
	const marker = "/workspace/.worktrees/"
	i := strings.Index(slash, marker)
	if i < 0 {
		return path
	}
	rest := slash[i+len(marker):]
	repo, _, _ := strings.Cut(rest, "/")
	if repo == "" {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	candidate := filepath.Join(home, "workspace", repo)
	if _, err := os.Stat(candidate); err == nil {
		return candidate
	}
	return path
}
