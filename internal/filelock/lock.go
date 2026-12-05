// Package filelock implements exclusive advisory locks on persistent lock files.
package filelock

import (
	"errors"
	"os"
	"time"
)

var ErrBusy = errors.New("lock acquisition timed out")

// Lock acquires an exclusive lock with a bounded wait. Close the file to
// release it. Keep the path on disk so every writer locks the same file.
func Lock(file *os.File, timeout, pollInterval time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		acquired, retryImmediately, err := tryLock(file)
		if err != nil || acquired {
			return err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return ErrBusy
		}
		if !retryImmediately {
			time.Sleep(min(remaining, pollInterval))
		}
	}
}
