// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package main

import (
	"os"

	"go.astrophena.name/base/filelock"
)

func (f *fetcher) isRunLocked() bool { return filelock.IsLocked(f.runLockPath()) }

func releaseRunLock(file *os.File) error { return file.Close() }
