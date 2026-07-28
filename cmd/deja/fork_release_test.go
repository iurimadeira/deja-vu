package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestForkReleasePublishesOnlyNativeArchives(t *testing.T) {
	read := func(path string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "..", path))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	config := read(".goreleaser.yaml")
	for _, forbidden := range []string{"      - windows", "brews:", "vshulcz/homebrew-tap"} {
		if strings.Contains(config, forbidden) {
			t.Fatalf("fork release config contains %q", forbidden)
		}
	}
	if !strings.Contains(config, "iurimadeira/deja-vu") {
		t.Fatal("fork release header does not point to iurimadeira/deja-vu")
	}
	release := read(".github/workflows/release.yml")
	for _, forbidden := range []string{"\n  npm:", "NPM_TOKEN", "TAP_GITHUB_TOKEN"} {
		if strings.Contains(release, forbidden) {
			t.Fatalf("fork release workflow contains %q", forbidden)
		}
	}
	mcp := read(".github/workflows/mcp-registry.yml")
	if !strings.Contains(mcp, "if: github.repository == 'vshulcz/deja-vu'") {
		t.Fatal("fork MCP publishing is not disabled")
	}
}
