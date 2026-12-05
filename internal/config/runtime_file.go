package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"qcode/internal/filelock"
)

const configLockTimeout = 10 * time.Second

// updateConfig serializes the whole read-modify-write transaction across
// processes. Keep the lock file in place even when config.toml is replaced.
// Callers hold w.mu when using the writer's in-memory settings.
func (w *RuntimePreferenceWriter) updateConfig(patch func([]byte) ([]byte, error)) error {
	if strings.TrimSpace(w.path) == "" {
		return errors.New("runtime preference path is empty")
	}
	path := filepath.Clean(w.path)
	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return fmt.Errorf("create user config directory %s: %w", parent, err)
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("lock config %s: %w", path, err)
	}
	defer lock.Close()
	if err := filelock.Lock(lock, configLockTimeout, 20*time.Millisecond); err != nil {
		if errors.Is(err, filelock.ErrBusy) {
			return fmt.Errorf("config %s busy: another qcode process is updating it", path)
		}
		return fmt.Errorf("lock config %s: %w", path, err)
	}
	data, mode, err := readRuntimeConfig(path)
	if err != nil {
		return err
	}
	updated, err := patch(data)
	if err != nil {
		return fmt.Errorf("update config %s: %w", path, err)
	}
	if bytes.Equal(data, updated) {
		return nil
	}
	if err := writeRuntimeConfigAtomically(path, updated, mode); err != nil {
		return fmt.Errorf("write config %s: %w", path, err)
	}
	return nil
}

func readRuntimeConfig(path string) ([]byte, os.FileMode, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0o600, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("read config %s: %w", path, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, 0, fmt.Errorf("stat config %s: %w", path, err)
	}
	return data, info.Mode().Perm(), nil
}

func writeRuntimeConfigAtomically(path string, data []byte, mode os.FileMode) error {
	parent := filepath.Dir(path)
	temporary, err := os.CreateTemp(parent, ".config.toml.tmp-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)

	if err := temporary.Chmod(mode.Perm()); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return err
	}
	return nil
}
