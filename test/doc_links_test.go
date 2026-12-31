package test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	openFence  = regexp.MustCompile("^(?:(?:[-*+]|[0-9]+[.)])\\s+)*(`{3,})[^`]*$")
	codeSpan   = regexp.MustCompile("`[^`]*`")
	linkTarget = regexp.MustCompile(`\]\(([^)\s]+)`)
	repoURL    = regexp.MustCompile(`^https://github\.com/mfittko/gway/(blob|tree)/main/`)
	otherURL   = regexp.MustCompile(`^[a-z]+:`)
)

// brokenLinks lists each link in the Markdown files below root that leads to no file or directory.
// shortcut: it finds only `[text](target)` on one line and ignores headings, extend it when another link breaks.
func brokenLinks(t *testing.T, root string) []string {
	t.Helper()
	var broken []string
	require.NoError(t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			hidden := strings.HasPrefix(d.Name(), ".") && rel != "." && rel != ".github"
			if hidden || rel == "tmp" || rel == "docs/issues" || d.Name() == "node_modules" {
				return fs.SkipDir
			}
			return nil
		}
		if filepath.Ext(rel) != ".md" || rel == "CHANGELOG.md" {
			return nil
		}
		dir := filepath.Dir(path)
		if filepath.Dir(rel) == "changes" && d.Name() != "README.md" {
			dir = root // the entry moves into CHANGELOG.md
		}
		open := "" // the backticks that opened the current code block
		for i, line := range strings.Split(readFile(t, path), "\n") {
			// "```bash" opens a block, also behind a list marker, only a bare fence of at least the same length closes it.
			fence := strings.TrimSpace(line)
			ticks := fence[:len(fence)-len(strings.TrimLeft(fence, "`"))]
			if m := openFence.FindStringSubmatch(fence); open == "" && m != nil {
				open = m[1]
			} else if ticks == fence && len(ticks) >= len(open) {
				open = ""
			}
			if open != "" {
				continue
			}
			for _, m := range linkTarget.FindAllStringSubmatch(codeSpan.ReplaceAllString(line, ""), -1) {
				target, _, _ := strings.Cut(m[1], "#")
				base := dir
				if prefix := repoURL.FindString(target); prefix != "" {
					base, target = root, target[len(prefix):]
				} else if otherURL.MatchString(target) {
					continue
				}
				if _, err := os.Stat(filepath.Join(base, target)); err != nil {
					broken = append(broken, fmt.Sprintf("%s:%d: %s", rel, i+1, m[1]))
				}
			}
		}
		return nil
	}))
	return broken
}

func TestDocLinks(t *testing.T) {
	assert.Empty(t, brokenLinks(t, ".."))
}

func TestBrokenLinks(t *testing.T) {
	root := t.TempDir()
	for name, body := range map[string]string{
		"docs/a.md": "[ok](../README.md#x) [dir](../docs/) [here](#x) [web](https://example.com/x) `[code](gone.md)`\n" +
			"```\n[code](gone.md)\n```\n" +
			"[one](gone.md#x), [two](https://github.com/mfittko/gway/blob/main/gone.md)\n" +
			"[ok](https://github.com/mfittko/gway/blob/main/docs/a.md)\n",
		"docs/stray.md":           "```\n```bash\n[code](gone.md)\n```\n[no](gone.md)\n",
		"docs/nested.md":          "````md\n```bash\n[code](gone.md)\n```\n[code](gone.md)\n````\n[no](gone.md)\n```\n````\n[no](gone.md)\n",
		"docs/inline.md":          "```make test``` runs the tests.\n[no](gone.md)\n",
		"docs/list.md":            "- ```bash\n  [code](gone.md)\n  ```\n  [no](gone.md)\n1. ```bash\n   [code](gone.md)\n   ```\n[no](gone.md)\n",
		"README.md":               "[title](gone.md \"Title\")\n",
		"CHANGELOG.md":            "[old](gone.md)\n",
		"docs/issues/b.md":        "[old](gone.md)\n",
		".bmad-core/e.md":         "[old](gone.md)\n",
		".github/agents/c.md":     "[`c`](gone.md)\n",
		"docs/.cache/d.md":        "[old](gone.md)\n",
		"tmp/f.md":                "[old](gone.md)\n",
		"web/node_modules/x/g.md": "[old](gone.md)\n",
		"changes/1-a.md":          "- [ok](docs/a.md) [no](../docs/a.md) (#1)\n",
		"changes/README.md":       "[ok](1-a.md)\n",
	} {
		path := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
	}
	assert.Equal(t, []string{
		".github/agents/c.md:1: gone.md",
		"README.md:1: gone.md",
		"changes/1-a.md:1: ../docs/a.md",
		"docs/a.md:5: gone.md#x",
		"docs/a.md:5: https://github.com/mfittko/gway/blob/main/gone.md",
		"docs/inline.md:2: gone.md",
		"docs/list.md:4: gone.md",
		"docs/list.md:8: gone.md",
		"docs/nested.md:7: gone.md",
		"docs/nested.md:10: gone.md",
		"docs/stray.md:5: gone.md",
	}, brokenLinks(t, root))
}
