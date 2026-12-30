package utils

import (
	"io/fs"
	"os"
)

// OpenAppend opens a file for appending and creates a missing file with mode 0600.
// It removes the rights of other users from an existing regular file.
// If this fails, modeErr is set and f is still open and usable. The caller logs modeErr as a warning.
func OpenAppend(path string) (f *os.File, modeErr, err error) {
	f, err = os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, nil, err
	}
	info, modeErr := f.Stat()
	if modeErr == nil {
		modeErr = removeOtherRights(info, f.Chmod)
	}
	return f, modeErr, nil
}

// RemoveOtherRights removes the rights of other users from a regular file and keeps the rights of the owner and the group.
// It does not open the file and does not change a device or a pipe.
func RemoveOtherRights(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	return removeOtherRights(info, func(mode fs.FileMode) error { return os.Chmod(path, mode) })
}

func removeOtherRights(info fs.FileInfo, chmod func(fs.FileMode) error) error {
	if !info.Mode().IsRegular() || info.Mode()&0007 == 0 {
		return nil
	}
	return chmod(info.Mode() &^ 0007)
}
