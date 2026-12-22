// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

//go:build unix

package main

import (
	"errors"
	"os"
	"syscall"
)

func (f *fetcher) isRunLocked() bool {
	file, err := os.Open(f.runLockPath())
	if err != nil {
		return false
	}
	// Match filelock.Acquire: a successful probe briefly owns the same lock.
	err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		_ = releaseRunLock(file)
		return false
	}
	file.Close()
	return errors.Is(err, syscall.EWOULDBLOCK)
}

// Unlock before closing: a child between fork and exec can still reference
// the same open file description, keeping a close-only lock alive.
func releaseRunLock(file *os.File) error {
	err := syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
	return errors.Join(err, file.Close())
}
