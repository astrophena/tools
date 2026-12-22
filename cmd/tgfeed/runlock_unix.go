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

// Unlock before closing: a child between fork and exec can still reference
// the same open file description, keeping a close-only lock alive.
func releaseRunLock(file *os.File) error {
	err := syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
	return errors.Join(err, file.Close())
}
