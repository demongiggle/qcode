// Package credentialfile validates metadata for OAuth and API key files.
package credentialfile

import (
	"fmt"
	"os"
	"runtime"
)

// Check validates both the directory entry and the opened file when called
// with the results of Lstat and File.Stat respectively.
func Check(stat os.FileInfo, path, kind string, maxFileSize int64) error {
	if stat.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s file %q must not be a symlink", kind, path)
	}
	if !stat.Mode().IsRegular() {
		return fmt.Errorf("%s file %q must be a regular file", kind, path)
	}
	if perm := stat.Mode().Perm(); runtime.GOOS != "windows" && perm != 0600 && perm != 0400 {
		return fmt.Errorf("%s file %q must have mode 0600 or 0400 (has %04o)", kind, path, perm)
	}
	if err := checkOwner(stat, path, kind); err != nil {
		return err
	}
	if stat.Size() > maxFileSize {
		return fmt.Errorf("%s file %q exceeds %d bytes", kind, path, maxFileSize)
	}
	return nil
}
