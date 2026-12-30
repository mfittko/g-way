package utils

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fileMode(t *testing.T, path string) fs.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	return info.Mode()
}

func TestOpenAppend_NewFileHasMode0600(t *testing.T) {
	defer syscall.Umask(syscall.Umask(0022))
	path := filepath.Join(t.TempDir(), "new.log")

	f, modeErr, err := OpenAppend(path)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	require.NoError(t, modeErr)
	assert.Equal(t, fs.FileMode(0600), fileMode(t, path))
}

func TestExistingFile_LosesOnlyTheRightsOfOthers(t *testing.T) {
	defer syscall.Umask(syscall.Umask(0022))
	for mode, want := range map[fs.FileMode]fs.FileMode{
		0644: 0640,
		0664: 0660,
		0666: 0660,
		0640: 0640,
		0600: 0600,
	} {
		t.Run(mode.String(), func(t *testing.T) {
			dir := t.TempDir()
			appended, changed := filepath.Join(dir, "appended"), filepath.Join(dir, "changed")
			for _, path := range []string{appended, changed} {
				require.NoError(t, os.WriteFile(path, []byte("old\n"), 0600))
				require.NoError(t, os.Chmod(path, mode))
			}

			for range 2 { // the second start changes nothing
				f, modeErr, err := OpenAppend(appended)
				require.NoError(t, err)
				require.NoError(t, modeErr)
				_, err = f.WriteString("new\n")
				require.NoError(t, err)
				require.NoError(t, f.Close())
				assert.Equal(t, want, fileMode(t, appended))

				require.NoError(t, RemoveOtherRights(changed))
				assert.Equal(t, want, fileMode(t, changed))
			}

			content, err := os.ReadFile(appended)
			require.NoError(t, err)
			assert.Equal(t, "old\nnew\nnew\n", string(content))
			content, err = os.ReadFile(changed)
			require.NoError(t, err)
			assert.Equal(t, "old\n", string(content))
		})
	}
}

func TestMissingPath_ReturnsError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "file")

	assert.ErrorIs(t, RemoveOtherRights(path), fs.ErrNotExist)

	f, modeErr, err := OpenAppend(path)
	assert.ErrorIs(t, err, fs.ErrNotExist)
	assert.NoError(t, modeErr)
	assert.Nil(t, f)
}

func TestDeviceAndPipe_KeepTheirMode(t *testing.T) {
	pipe := filepath.Join(t.TempDir(), "pipe")
	require.NoError(t, syscall.Mkfifo(pipe, 0600))
	require.NoError(t, os.Chmod(pipe, 0666))
	reader, err := os.OpenFile(pipe, os.O_RDWR, 0) // without a reader, opening the pipe for writing blocks
	require.NoError(t, err)
	defer func() { _ = reader.Close() }()

	for _, path := range []string{os.DevNull, pipe} {
		before := fileMode(t, path)
		require.NotZero(t, before.Perm()&0007)

		assert.NoError(t, RemoveOtherRights(path))
		f, modeErr, err := OpenAppend(path)
		require.NoError(t, err)
		assert.NoError(t, modeErr)
		assert.NoError(t, f.Close())
		assert.Equal(t, before, fileMode(t, path))
	}
}

// unchangeableFile returns a writable regular file with rights for others whose owner cannot change the mode.
func unchangeableFile(t *testing.T) string {
	t.Helper()
	switch runtime.GOOS {
	case "linux":
		return "/proc/self/comm"
	case "darwin":
		path := filepath.Join(t.TempDir(), "append-only")
		require.NoError(t, os.WriteFile(path, nil, 0600))
		require.NoError(t, os.Chmod(path, 0644))
		require.NoError(t, exec.Command("chflags", "uappnd", path).Run())
		t.Cleanup(func() { assert.NoError(t, exec.Command("chflags", "nouappnd", path).Run()) })
		return path
	default:
		t.Skip("no such file is known for this system")
		return ""
	}
}

func TestFailedModeChange_ReturnsErrorAndKeepsTheFileOpen(t *testing.T) {
	path := unchangeableFile(t)

	assert.ErrorContains(t, RemoveOtherRights(path), path)

	f, modeErr, err := OpenAppend(path)
	require.NoError(t, err)
	assert.ErrorContains(t, modeErr, path)
	_, err = f.WriteString("utils.test")
	assert.NoError(t, err)
	assert.NoError(t, f.Close())
}
