//go:build unix

package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// Only direct children of the system /tmp are eligible. Do not use TMPDIR:
// it can name a workspace or another arbitrary directory.
func directTempPath(path string) bool { return filepath.Dir(path) == "/tmp" }

// /tmp is shared. Check the opened descriptor before reading a diff or
// truncating anything. Never follow a link or block on a named pipe.
func openTempTarget(path string, write bool) (*os.File, error) {
	flags := os.O_RDONLY
	if write {
		flags = os.O_WRONLY | os.O_CREATE
	}
	f, err := os.OpenFile(path, flags|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY, 0600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil {
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.Mode().IsRegular() || int(st.Uid) != os.Geteuid() || st.Nlink != 1 {
			err = fmt.Errorf("temporary target %q must be a regular file owned by the current user with one link", path)
		}
	}
	if err == nil && write {
		err = f.Truncate(0)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
