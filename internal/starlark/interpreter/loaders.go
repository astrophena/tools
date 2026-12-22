// Copyright 2018 The LUCI Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package interpreter

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"go.starlark.net/starlark"
)

// FSLoader loads files from fsys.
func FSLoader(fsys fs.FS) Loader {
	return func(path string) (starlark.StringDict, string, error) {
		switch body, err := fs.ReadFile(fsys, path); {
		case errors.Is(err, fs.ErrNotExist):
			return nil, "", ErrNoModule
		case err != nil:
			return nil, "", err
		default:
			return nil, string(body), nil
		}
	}
}

const maxModuleSize = 16 << 20

// FileSystemLoader loads files relative to root.
func FileSystemLoader(root string) Loader {
	absRoot, absErr := filepath.Abs(root)
	return func(path string) (starlark.StringDict, string, error) {
		if absErr != nil {
			return nil, "", absErr
		}
		relPath := filepath.FromSlash(path)
		abs := filepath.Join(absRoot, relPath)
		rel, err := filepath.Rel(absRoot, abs)
		if err != nil {
			return nil, "", fmt.Errorf("failed to calculate relative path: %w", err)
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, "", errors.New("outside the package root")
		}

		dir, err := os.OpenRoot(absRoot)
		if err != nil {
			return nil, "", err
		}
		defer dir.Close()

		f, err := dir.Open(rel)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, "", ErrNoModule
		}
		if err != nil {
			return nil, "", err
		}
		defer f.Close()

		body, err := io.ReadAll(io.LimitReader(f, maxModuleSize+1))
		if err != nil {
			return nil, "", err
		}
		if len(body) > maxModuleSize {
			return nil, "", fmt.Errorf("module %q exceeds %d bytes", path, maxModuleSize)
		}
		return nil, string(body), nil
	}
}

// MemoryLoader loads source strings from files.
func MemoryLoader(files map[string]string) Loader {
	return func(path string) (starlark.StringDict, string, error) {
		body, ok := files[path]
		if !ok {
			return nil, "", ErrNoModule
		}
		return nil, body, nil
	}
}
