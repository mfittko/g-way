package test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const oldChangelog = "# Changelog\n\n---\n\n## v1.0.0 (January 01, 2026)\n\n### Fixed\n\n- Old entry\n"

func assembleChangelog(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	script, err := filepath.Abs("../scripts/assemble-changelog.sh")
	require.NoError(t, err)
	// Go caches a passing test and does not see what Bash reads. This read makes Go repeat the test after a change of the script.
	_, err = os.Stat(script)
	require.NoError(t, err)
	cmd := exec.Command("bash", append([]string{script}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func changelogDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "changes"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "CHANGELOG.md"), []byte(oldChangelog), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "changes/README.md"), []byte("# Format\n"), 0o644))
	for name, body := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "changes", name), []byte(body), 0o644))
	}
	return dir
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(b)
}

func TestPendingChangelogFiles(t *testing.T) {
	// Go caches a passing test and does not see what Bash reads. This read makes Go repeat the test after a change in changes/.
	_, err := os.ReadDir("../changes")
	require.NoError(t, err)
	out, err := assembleChangelog(t, "..")
	require.NoError(t, err, out)
}

func TestAssembleChangelog(t *testing.T) {
	dir := changelogDir(t, map[string]string{
		"2-b.md": "### Fixed\n\n- Fix (#2)\n",
		"1-a.md": "- Default section (#1)\n- " + strings.Repeat("ü", 193) + " (#1)",
		"3-c.md": "### Added\n- New (#3, #4)\n",
		"4-d.md": "### Changed\n- Later (#4)\n",
	})
	out, err := assembleChangelog(t, dir, "v1.1.0")
	require.NoError(t, err, out)

	got := readFile(t, filepath.Join(dir, "CHANGELOG.md"))
	want := `^# Changelog\n\n---\n\n## v1\.1\.0 \([A-Z][a-z]+ \d\d, \d{4}\)\n\n` +
		`### Changed\n\n- Default section \(#1\)\n- ü+ \(#1\)\n- Later \(#4\)\n\n` +
		`### Added\n\n- New \(#3, #4\)\n\n### Fixed\n\n- Fix \(#2\)\n\n## v1\.0\.0 `
	assert.Regexp(t, want, got)
	assert.True(t, strings.HasSuffix(got, oldChangelog[strings.Index(oldChangelog, "## v1"):]))
	left, err := filepath.Glob(filepath.Join(dir, "changes/*"))
	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(dir, "changes/README.md")}, left)

	out, err = assembleChangelog(t, dir, "v1.2.0")
	require.Error(t, err)
	assert.Contains(t, out, "has no entry")
	assert.Equal(t, got, readFile(t, filepath.Join(dir, "CHANGELOG.md")))
}

func TestAssembleChangelogRefuses(t *testing.T) {
	good := "- Good (#1)\n"
	tests := map[string]struct{ version, file, body, want string }{
		"version":         {"1.1.0", "z.md", good, "is not a version"},
		"known version":   {"v1.0.0", "z.md", good, "already has the heading v1.0.0, see docs/release-process.md"},
		"no link":         {"v1.1.0", "z.md", "- Text\n", "z.md"},
		"continuation":    {"v1.1.0", "z.md", "- Text\n  more (#1)\n", "z.md"},
		"wrong heading":   {"v1.1.0", "z.md", "## Added\n- Text (#1)\n", "z.md"},
		"second heading":  {"v1.1.0", "z.md", "### Added\n- Text (#1)\n### Fixed\n- Text (#1)\n", "z.md"},
		"bold":            {"v1.1.0", "z.md", "- **Text** more (#1)\n", "z.md: this entry starts with bold"},
		"bold underscore": {"v1.1.0", "z.md", "- __Text__ more (#1)\n", "z.md: this entry starts with bold"},
		"too long":        {"v1.1.0", "z.md", "- " + strings.Repeat("x", 194) + " (#1)\n", "201 characters"},
		"empty":           {"v1.1.0", "z.md", "\n", "has no entry"},
		"no .md file":     {"v1.1.0", "z.txt", good, "z.txt"},
		"only a heading":  {"v1.1.0", "z.md", "### Added\n", "has no entry"},
		"windows newline": {"v1.1.0", "z.md", "- Text (#1)\r\n", "z.md"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			dir := changelogDir(t, map[string]string{"a.md": good, tt.file: tt.body})
			out, err := assembleChangelog(t, dir, tt.version)
			require.Error(t, err)
			assert.Contains(t, out, tt.want)
			assert.Equal(t, oldChangelog, readFile(t, filepath.Join(dir, "CHANGELOG.md")))
			assert.Equal(t, good, readFile(t, filepath.Join(dir, "changes/a.md")))
			assert.Equal(t, tt.body, readFile(t, filepath.Join(dir, "changes", tt.file)))
		})
	}

	changelogs := map[string]struct{ old, want string }{
		"Unreleased":                 {"## Unreleased\n\n- Old (#1)\n\n" + oldChangelog, "has a section Unreleased"},
		"known version without date": {"# Changelog\n\n## v1.1.0\n\n- Old (#1)\n", "already has the heading v1.1.0"},
		"no version heading":         {"# Changelog\n", "has no version heading"},
	}
	for name, tt := range changelogs {
		t.Run(name, func(t *testing.T) {
			dir := changelogDir(t, map[string]string{"a.md": good})
			path := filepath.Join(dir, "CHANGELOG.md")
			require.NoError(t, os.WriteFile(path, []byte(tt.old), 0o644))
			out, err := assembleChangelog(t, dir, "v1.1.0")
			require.Error(t, err)
			assert.Contains(t, out, tt.want)
			assert.Equal(t, tt.old, readFile(t, path))
			assert.Equal(t, good, readFile(t, filepath.Join(dir, "changes/a.md")))
		})
	}

	irregular := map[string]func(path string) error{
		"symbolic link": func(path string) error { return os.Symlink("a.md", path) },
		"directory":     func(path string) error { return os.Mkdir(path, 0o755) },
	}
	for name, create := range irregular {
		t.Run(name, func(t *testing.T) {
			dir := changelogDir(t, map[string]string{"a.md": good})
			path := filepath.Join(dir, "changes/z.md")
			require.NoError(t, create(path))
			out, err := assembleChangelog(t, dir, "v1.1.0")
			require.Error(t, err)
			assert.Contains(t, out, "z.md is not a regular")
			assert.Equal(t, oldChangelog, readFile(t, filepath.Join(dir, "CHANGELOG.md")))
			assert.Equal(t, good, readFile(t, filepath.Join(dir, "changes/a.md")))
			_, err = os.Lstat(path)
			assert.NoError(t, err)
		})
	}
}
