package credentialfile

import (
	"fmt"
	"os"
	"syscall"
)

func checkOwner(stat os.FileInfo, path, kind string) error {
	native, ok := stat.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s file %q ownership unknown", kind, path)
	}
	if native.Uid != uint32(os.Getuid()) {
		return fmt.Errorf("%s file %q must be owned by the current user", kind, path)
	}
	return nil
}
