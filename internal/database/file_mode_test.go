package database

import (
	"bytes"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sqliteOpeners are the two functions that open a SQLite file.
var sqliteOpeners = map[string]func(path string) (*DB, error){
	"New": func(path string) (*DB, error) {
		return New(Config{Path: path, MaxOpenConns: 2, MaxIdleConns: 2})
	},
	"NewFromConfig": func(path string) (*DB, error) {
		return NewFromConfig(FullConfig{Driver: DriverSQLite, Path: path, MaxOpenConns: 2, MaxIdleConns: 2})
	},
}

func forEachOpener(t *testing.T, test func(t *testing.T, open func(path string) *DB)) {
	for name, opener := range sqliteOpeners {
		t.Run(name, func(t *testing.T) {
			defer syscall.Umask(syscall.Umask(0022))
			test(t, func(path string) *DB {
				db, err := opener(path)
				require.NoError(t, err)
				t.Cleanup(func() { _ = db.Close() })
				return db
			})
		})
	}
}

// assertSQLiteModes checks the database file, -wal and -shm. The database must be open, because SQLite deletes the last two.
func assertSQLiteModes(t *testing.T, path string, want fs.FileMode) {
	t.Helper()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		info, err := os.Stat(path + suffix)
		require.NoError(t, err)
		assert.Equal(t, want, info.Mode(), "mode of the file %q", path+suffix)
	}
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	return &buf
}

func TestSQLiteFileMode_NewFiles(t *testing.T) {
	forEachOpener(t, func(t *testing.T, open func(string) *DB) {
		path := filepath.Join(t.TempDir(), "data", "proxy.db")
		logs := captureLog(t)
		db := open(path)
		assertSQLiteModes(t, path, 0600)

		require.NoError(t, db.Close())
		open(path)
		assertSQLiteModes(t, path, 0600)
		assert.Empty(t, logs.String())
	})
}

func TestSQLiteFileMode_CompletesEmptyFileOfACrash(t *testing.T) {
	forEachOpener(t, func(t *testing.T, open func(string) *DB) {
		path := filepath.Join(t.TempDir(), "proxy.db")
		require.NoError(t, os.WriteFile(path, nil, 0600))

		db := open(path)

		var projects int
		require.NoError(t, db.DB().QueryRow("SELECT COUNT(*) FROM projects").Scan(&projects))
		assertSQLiteModes(t, path, 0600)
	})
}

func TestSQLiteFileMode_ExistingFilesLoseOnlyTheRightsOfOthers(t *testing.T) {
	for mode, want := range map[fs.FileMode]fs.FileMode{
		0644: 0640,
		0664: 0660,
		0666: 0660,
		0640: 0640,
		0600: 0600,
	} {
		t.Run(mode.String(), func(t *testing.T) {
			forEachOpener(t, func(t *testing.T, open func(string) *DB) {
				path := filepath.Join(t.TempDir(), "proxy.db")
				earlier := open(path) // stays open, so -wal and -shm stay
				_, err := earlier.DB().Exec("CREATE TABLE kept (value TEXT); INSERT INTO kept VALUES ('old')")
				require.NoError(t, err)
				for _, suffix := range []string{"", "-wal", "-shm"} {
					require.NoError(t, os.Chmod(path+suffix, mode))
				}

				for range 2 { // the second start changes nothing
					var value string
					require.NoError(t, open(path).DB().QueryRow("SELECT value FROM kept").Scan(&value))
					assert.Equal(t, "old", value)
					assertSQLiteModes(t, path, want)
				}
			})
		})
	}
}

func TestSQLiteFileMode_Symlink(t *testing.T) {
	forEachOpener(t, func(t *testing.T, open func(string) *DB) {
		dir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(dir, "volume"), 0700))
		target, link := filepath.Join(dir, "volume", "target.db"), filepath.Join(dir, "link.db")
		require.NoError(t, os.Symlink(filepath.Join("volume", "target.db"), link))

		open(link) // the target does not exist yet
		assertSQLiteModes(t, target, 0600)

		for _, suffix := range []string{"", "-wal", "-shm"} {
			require.NoError(t, os.Chmod(target+suffix, 0644))
		}
		open(link)
		assertSQLiteModes(t, target, 0640)
	})

	t.Run("below a symlinked directory, .. counts from the real directory", func(t *testing.T) {
		forEachOpener(t, func(t *testing.T, open func(string) *DB) {
			dir := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "real", "nested"), 0700))
			require.NoError(t, os.Symlink(filepath.Join("real", "nested"), filepath.Join(dir, "linked")))
			require.NoError(t, os.Symlink(filepath.Join("..", "target.db"), filepath.Join(dir, "real", "nested", "link.db")))

			open(filepath.Join(dir, "linked", "link.db")) // the target does not exist yet
			assertSQLiteModes(t, filepath.Join(dir, "real", "target.db"), 0600)
			assert.NoFileExists(t, filepath.Join(dir, "target.db"))
		})
	})
}

func TestSQLiteFileMode_PathWithQuery(t *testing.T) {
	forEachOpener(t, func(t *testing.T, open func(string) *DB) {
		dir := t.TempDir()
		open(filepath.Join(dir, "proxy.db") + "?cache=private")

		info, err := os.Stat(filepath.Join(dir, "proxy.db"))
		require.NoError(t, err)
		assert.Equal(t, fs.FileMode(0600), info.Mode())
		stray, err := filepath.Glob(filepath.Join(dir, "*[?]*"))
		require.NoError(t, err)
		assert.Empty(t, stray)
	})
}

func TestRestrictSQLiteFiles_SkipsPathsWithoutAPlainFile(t *testing.T) {
	t.Chdir(t.TempDir())
	logs := captureLog(t)
	for _, path := range []string{"", ":memory:", ":memory:?cache=shared", "file:proxy.db", "file::memory:?cache=shared"} {
		restrictSQLiteFiles(path)
	}
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	assert.Empty(t, entries)
	assert.Empty(t, logs.String())
}

func TestSQLiteFileMode_FailureIsAWarning(t *testing.T) {
	t.Run("SQLite reports the error when the file cannot be created", func(t *testing.T) {
		for name, opener := range sqliteOpeners {
			t.Run(name, func(t *testing.T) {
				logs := captureLog(t)
				path := filepath.Join(t.TempDir(), strings.Repeat("x", 300)) // longer than a file name can be
				_, err := opener(path)
				assert.ErrorContains(t, err, "failed to ping")
				assert.Contains(t, logs.String(), "Warning")
				assert.Contains(t, logs.String(), path)
			})
		}
	})

	t.Run("the program continues when the mode cannot be changed", func(t *testing.T) {
		forEachOpener(t, func(t *testing.T, open func(string) *DB) {
			dir := t.TempDir()
			path := filepath.Join(dir, "proxy.db")
			// Two links in a row without a target: SQLite creates the target, but the mode change does not find it.
			require.NoError(t, os.Symlink("second.db", path))
			require.NoError(t, os.Symlink("target.db", filepath.Join(dir, "second.db")))
			logs := captureLog(t)
			open(path)
			assert.Contains(t, logs.String(), "Warning")
			assert.Contains(t, logs.String(), filepath.Join(dir, "second.db"))
		})
	})
}
