// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

//go:build unix

package main

import (
	"os"
	"testing"

	"go.astrophena.name/base/filelock"
	"golang.org/x/sys/unix"
)

func TestReleaseRunLockWithDuplicate(t *testing.T) {
	f := &fetcher{stateDir: t.TempDir()}
	owner, err := filelock.Acquire(f.runLockPath())
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()

	// A child between fork and exec holds a reference to the same open file
	// description. Keep a duplicate open to reproduce this without timing a fork.
	fd, err := unix.FcntlInt(owner.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	duplicate := os.NewFile(uintptr(fd), owner.Name())
	defer duplicate.Close()

	if err := releaseRunLock(owner); err != nil {
		t.Fatal(err)
	}
	release, err := f.tryLockRun()
	if err != nil {
		t.Fatalf("reacquire while the duplicate is open: %v", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
}
