//go:build darwin || linux

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// lockProfiles takes a non-blocking advisory lock per validated profile.
// Keep the files in place: unlinking a lock file lets two callers lock
// different inodes. Closing the descriptors (even on process exit) releases
// the locks. Read-only commands never need one.
func lockProfiles(profiles []string) (func(), error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(home, ".slimulator")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	var files []*os.File
	unlock := func() {
		for _, f := range files {
			_ = f.Close()
		}
	}
	for _, name := range profiles {
		f, err := os.OpenFile(filepath.Join(dir, name+".lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			unlock()
			return nil, err
		}
		files = append(files, f)
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			unlock()
			if errors.Is(err, syscall.EWOULDBLOCK) {
				return nil, busyError{name}
			}
			return nil, fmt.Errorf("lock %s: %w", name, err)
		}
	}
	return unlock, nil
}
