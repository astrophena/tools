// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package golang

import (
	"debug/buildinfo"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	boot "go.astrophena.name/tools/cmd/boot/internal"
	"go.astrophena.name/tools/cmd/boot/internal/testutil"

	"go.starlark.net/starlark"
)

func TestGoInstallCreatesOneActionPerPackage(t *testing.T) {
	root := t.TempDir()
	rt := &boot.Runtime{
		Root: root,
	}
	h := testutil.NewTask(t, "test")

	m := &module{
		rt: rt,
	}
	_, err := m.install(h.Thread, starlark.NewBuiltin("go.install", m.install), starlark.Tuple{
		starlark.NewList([]starlark.Value{
			starlark.String("example.com/one@latest"),
			starlark.String("example.com/two@latest"),
		}),
	}, nil)
	if err != nil {
		t.Fatalf("go.install failed: %v", err)
	}
	if len(h.Actions) != 2 {
		t.Fatalf("got %d actions, want 2", len(h.Actions))
	}
	if got := h.Actions[0].Summary; !strings.Contains(got, "example.com/one@latest") {
		t.Errorf("first action summary = %q", got)
	}
	if got := h.Actions[1].Summary; !strings.Contains(got, "example.com/two@latest") {
		t.Errorf("second action summary = %q", got)
	}
}

func TestGoInstallLocalConditions(t *testing.T) {
	root := t.TempDir()
	localDir := filepath.Join(root, "src")
	if err := os.Mkdir(localDir, 0o755); err != nil {
		t.Fatal(err)
	}

	rt := &boot.Runtime{
		Root: root,
	}
	h := testutil.NewTask(t, "test")

	m := &module{
		rt: rt,
	}
	_, err := m.installLocal(h.Thread, starlark.NewBuiltin("go.install_local", m.installLocal), nil, []starlark.Tuple{
		{starlark.String("package"), starlark.String("example.com/tool")},
		{starlark.String("cwd"), starlark.String(localDir)},
	})
	if err != nil {
		t.Fatalf("go.install_local failed: %v", err)
	}
	if len(h.Actions) != 2 {
		t.Fatalf("got %d actions, want 2", len(h.Actions))
	}

	res, err := h.Actions[0].Apply(t.Context(), true)
	if err != nil {
		t.Fatalf("apply failed: %v", err)
	}
	if res != boot.ResultChange {
		t.Errorf("got result %v, want %v", res, boot.ResultChange)
	}
	res, err = h.Actions[1].Apply(t.Context(), true)
	if err != nil {
		t.Fatalf("apply failed: %v", err)
	}
	if res != boot.ResultSkip {
		t.Errorf("got result %v, want %v", res, boot.ResultSkip)
	}
}

func TestProxyUpToDateFixedVersion(t *testing.T) {
	t.Parallel()
	info := &buildinfo.BuildInfo{
		Path: "example.com/tool",
		Main: debug.Module{
			Path:    "example.com/tool",
			Version: "v1.2.3",
		},
	}
	upToDate, err := proxyUpToDate(t.Context(), "", "example.com/tool@v1.2.3", info)
	if err != nil {
		t.Fatal(err)
	}
	if !upToDate {
		t.Fatal("fixed version should be up to date")
	}
}

func TestProxyUpToDateUsesFallback(t *testing.T) {
	// The first HTTP proxy does not know this module. The Go command must
	// fall back to the file proxy instead of failing at the first response.
	empty := httptest.NewServer(http.NotFoundHandler())
	defer empty.Close()
	populated := t.TempDir()
	dir := filepath.Join(populated, "example.com", "hello", "@v")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"list":        "v1.2.3\n",
		"v1.2.3.info": `{"Version":"v1.2.3","Time":"2026-05-30T00:00:00Z"}`,
		"v1.2.3.mod":  "module example.com/hello\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOPROXY", empty.URL+",file://"+populated)
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOPRIVATE", "")
	t.Setenv("GONOPROXY", "none")
	t.Setenv("GOMODCACHE", t.TempDir())
	t.Setenv("GO111MODULE", "on")
	t.Setenv("GOWORK", "off")
	info := &buildinfo.BuildInfo{Main: debug.Module{Path: "example.com/hello", Version: "v1.2.3"}}
	current, err := proxyUpToDate(t.Context(), t.TempDir(), "example.com/hello@latest", info)
	if err != nil || !current {
		t.Fatalf("proxyUpToDate = %v, %v; want true, nil", current, err)
	}
}

func TestLocalUpToDate(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found in PATH")
	}

	root := t.TempDir()
	testutil.RunGit(t, root, "init")
	testutil.RunGit(t, root, "config", "user.email", "test@example.com")
	testutil.RunGit(t, root, "config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/tool\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, root, "add", "go.mod")
	testutil.RunGit(t, root, "commit", "-m", "initial")
	head := strings.TrimSpace(testutil.RunGitOutput(t, root, "rev-parse", "HEAD"))

	info := &buildinfo.BuildInfo{
		Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: head},
			{Key: "vcs.modified", Value: "false"},
		},
	}
	if !localUpToDate(t.Context(), root, info) {
		t.Fatal("clean checkout with matching revision should be up to date")
	}

	if err := os.WriteFile(filepath.Join(root, "dirty.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if localUpToDate(t.Context(), root, info) {
		t.Fatal("dirty checkout should not be up to date")
	}
}
