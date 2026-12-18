//go:build !linux

package credentialfile

import "os"

// The UID check is Linux-specific.
func checkOwner(os.FileInfo, string, string) error { return nil }
