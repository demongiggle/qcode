//go:build !windows

package credentialfile

import "os"

func Open(path string) (*os.File, error) { return os.Open(path) }

// Unix permission checks use the metadata already obtained with Lstat.
func CheckReplacement(path string) error { return nil }

func CreateTemp(dir, prefix string) (*os.File, error) {
	return os.CreateTemp(dir, prefix+"*")
}
