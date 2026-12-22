// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package packages

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	boot "go.astrophena.name/tools/cmd/boot/internal"
	"go.astrophena.name/tools/cmd/boot/internal/testutil"

	"go.starlark.net/starlark"
)

func TestPackageManagerMissing(t *testing.T) {
	cases := map[string]struct {
		manager string
		scripts map[string]string
	}{
		"apt": {
			manager: "apt",
			scripts: map[string]string{
				"dpkg-query": `#!/bin/sh
for arg in "$@"; do
    case "$arg" in
    installed) echo "installed install ok installed" ;;
    missing) ;;
    esac
done
`,
			},
		},
		"pacman": {
			manager: "pacman",
			scripts: map[string]string{
				"pacman": `#!/bin/sh
for arg in "$@"; do
    case "$arg" in
    missing) echo "missing"; exit 127 ;;
    esac
done
exit 0
`,
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			testutil.Commands(t, tc.scripts)
			pm, err := packageManagerByName(&boot.Runtime{Getenv: os.Getenv}, tc.manager)
			if err != nil {
				t.Fatal(err)
			}
			missing, err := pm.missing(t.Context(), []string{"installed", "missing"})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(missing, []string{"missing"}) {
				t.Fatalf("missing = %v, want [missing]", missing)
			}
		})
	}
}

func TestPackageManagerAptUpdate(t *testing.T) {
	t.Setenv("TERMUX_VERSION", "")
	t.Setenv("PREFIX", "")

	testutil.Commands(t, map[string]string{
		"apt-get": `#!/bin/sh
case "$*" in
"--error-on=any update") phase=refresh ;;
"--simulate --with-new-pkgs -o Dir::Cache::pkgcache= -o Dir::Cache::srcpkgcache= upgrade") phase=simulate ;;
"--with-new-pkgs --assume-yes upgrade") phase=upgrade ;;
*) printf 'unexpected apt-get arguments: %s\n' "$*" >&2; exit 2 ;;
esac
printf '%s\n' "$phase" >> "$BOOT_APT_LOG"
if [ "$phase" = "$BOOT_APT_FAILURE" ]; then
    printf '%s failed in fixture\n' "$phase" >&2
    exit 100
fi
case "$phase" in
simulate)
    if [ ! -f "$BOOT_APT_STATE" ]; then
        printf '%s\n' 'Inst git [1.0] (1.1 local [arm64])' 'Conf git (1.1 local [arm64])' 'Conf curl (1.0 local [arm64])'
    else
        printf '%s\n' '0 upgraded, 0 newly installed, 0 to remove and 0 not upgraded.'
    fi ;;
upgrade) : > "$BOOT_APT_STATE" ;;
esac
`,
		"sudo": `#!/bin/sh
printf 'sudo ' >> "$BOOT_APT_LOG"
while [ "$1" = "-n" ] || [ "$1" = "--" ]; do
	shift
done
exec "$@"
`,
	})

	cases := map[string]struct {
		dryRun      bool
		failure     string
		wantResults []boot.Result
		wantCalls   []string
	}{
		"plan": {
			dryRun:      true,
			wantResults: []boot.Result{boot.ResultChange},
			wantCalls:   []string{"simulate"},
		},
		"apply_then_skip": {
			wantResults: []boot.Result{boot.ResultChange, boot.ResultSkip},
			wantCalls:   []string{"refresh", "simulate", "upgrade", "refresh", "simulate"},
		},
		"refresh_failed": {
			failure:     "refresh",
			wantResults: []boot.Result{""},
			wantCalls:   []string{"refresh"},
		},
		"simulation_failed": {
			failure:     "simulate",
			wantResults: []boot.Result{""},
			wantCalls:   []string{"refresh", "simulate"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, "apt.log")
			t.Setenv("BOOT_APT_LOG", log)
			t.Setenv("BOOT_APT_STATE", filepath.Join(dir, "upgraded"))
			t.Setenv("BOOT_APT_FAILURE", tc.failure)

			h := testutil.NewTask(t, "test")
			m := &module{
				rt:          &boot.Runtime{},
				managerName: "apt",
			}
			for _, want := range tc.wantResults {
				action := h.EmitOne("pkg.update", m.update, nil, nil)
				result, err := action.Apply(t.Context(), tc.dryRun)
				if tc.failure == "" {
					if err != nil {
						t.Fatal(err)
					}
				} else if err == nil || !strings.Contains(err.Error(), tc.failure+" failed in fixture") {
					t.Fatalf("error = %v, want %s failure", err, tc.failure)
				}
				if result != want {
					t.Fatalf("result = %q, want %q", result, want)
				}
				if tc.dryRun && action.Describe() != "update system with apt: would update curl, git" {
					t.Fatalf("description = %q", action.Describe())
				}
			}

			calls, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			want := slices.Clone(tc.wantCalls)
			if !tc.dryRun && m.rt.NeedsSudo() {
				for i := range want {
					want[i] = "sudo " + want[i]
				}
			}
			if got := strings.Split(strings.TrimSpace(string(calls)), "\n"); !slices.Equal(got, want) {
				t.Fatalf("APT calls = %q, want %q", got, want)
			}
		})
	}
}

func TestPackageManagerPacmanUpdates(t *testing.T) {
	cases := map[string]struct {
		scripts       map[string]string
		want          []string
		wantLocalLink bool
	}{
		"available": {
			scripts: map[string]string{
				"fakeroot": `#!/bin/sh
if [ "$1" != "--" ] || [ "$2" != "pacman" ] || [ "$3" != "-Sy" ]; then
	exit 1
fi
exit 0
`,
				"pacman": `#!/bin/sh
case "$1" in
-Qu)
	echo "linux 1-1 -> 1-2"
	echo "ignored 1-1 -> 1-2 [ignored]"
	exit 0 ;;
*) exit 1 ;;
esac
`,
			},
			want:          []string{"linux"},
			wantLocalLink: true,
		},
		"none": {
			scripts: map[string]string{
				"pacman": `#!/bin/sh
case "$1" in
-Qu) exit 1 ;;
*) exit 1 ;;
esac
`,
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			rt, cache := newPacmanRuntime(t, tc.scripts)
			updates, err := (pacmanManager{rt: rt}).updates(t.Context(), false)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(updates, tc.want) {
				t.Fatalf("updates = %v, want %v", updates, tc.want)
			}
			if tc.wantLocalLink {
				if _, err := os.Lstat(filepath.Join(cache, "boot", "pacman", "local")); err != nil {
					t.Fatalf("local database link was not created: %v", err)
				}
			}
		})
	}
}

func TestPacmanRebootRequired(t *testing.T) {
	cases := map[string]struct {
		packages []string
		output   string
		exitCode int
		want     []string
		wantErr  bool
	}{
		"kernel_module_owners": {
			packages: []string{"linux", "git", "nvidia-open"},
			output: strings.Join([]string{
				"linux /usr/lib/modules/6.15.1-arch1-1/kernel/fs/btrfs/btrfs.ko.zst",
				"git /usr/bin/git",
				"nvidia-open /usr/lib/modules/6.15.1-arch1-1/extramodules/nvidia.ko.zst",
			}, "\n"),
			want: []string{"linux", "nvidia-open"},
		},
		"duplicate_module_paths": {
			packages: []string{"linux"},
			output: strings.Join([]string{
				"linux /usr/lib/modules/",
				"linux /usr/lib/modules/6.15.1-arch1-1/vmlinuz",
			}, "\n"),
			want: []string{"linux"},
		},
		"ordinary_packages": {
			packages: []string{"git"},
			output:   "git /usr/bin/git",
		},
		"query_failure": {
			packages: []string{"linux"},
			exitCode: 1,
			wantErr:  true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			testutil.Commands(t, map[string]string{
				"pacman": fmt.Sprintf("#!/bin/sh\nprintf '%%b' %q\nexit %d\n", tc.output, tc.exitCode),
			})

			got, err := pacmanRebootRequired(t.Context(), tc.packages)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, want error %v", err, tc.wantErr)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("packages = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestUpdateDescribesPacmanUpdatesInPlan(t *testing.T) {
	rt, cache := newPacmanRuntime(t, map[string]string{
		"pacman": `#!/bin/sh
case "$1" in
-Qu)
	echo "linux 1-1 -> 1-2"
	echo "git 1-1 -> 1-2"
	exit 0 ;;
-Ql)
	echo "linux /usr/lib/modules/6.15.1-arch1-1/vmlinuz"
	echo "git /usr/bin/git"
	exit 0 ;;
*) exit 1 ;;
esac
`,
	})
	h := testutil.NewTask(t, "test")
	m := &module{
		rt:          rt,
		managerName: "pacman",
	}
	action := h.EmitOne("pkg.update", m.update, nil, nil)
	result, warnings, err := testutil.RunAction(t.Context(), action, true)
	if err != nil {
		t.Fatal(err)
	}
	if result != boot.ResultChange {
		t.Fatalf("result = %s, want %s", result, boot.ResultChange)
	}
	if got, want := action.Describe(), "update system with pacman: would update linux, git"; got != want {
		t.Fatalf("description = %q, want %q", got, want)
	}
	if got, want := warnings, []string{"reboot will be required after updating linux"}; !slices.Equal(got, want) {
		t.Fatalf("warnings = %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(cache, "boot")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("plan wrote package cache: %v", err)
	}
}

func newPacmanRuntime(t *testing.T, scripts map[string]string) (*boot.Runtime, string) {
	t.Helper()
	systemDB := filepath.Join(t.TempDir(), "pacman")
	if err := os.MkdirAll(filepath.Join(systemDB, "local"), 0o755); err != nil {
		t.Fatal(err)
	}
	commands := map[string]string{
		"fakeroot":    "#!/bin/sh\nexit 0\n",
		"pacman-conf": "#!/bin/sh\necho " + systemDB + "\n",
	}
	maps.Copy(commands, scripts)
	testutil.Commands(t, commands)
	cache := t.TempDir()
	return &boot.Runtime{
		Getenv: func(key string) string {
			if key == "XDG_CACHE_HOME" {
				return cache
			}
			return os.Getenv(key)
		},
	}, cache
}

type stubManager struct {
	pending        []string
	rebootPackages []string
	updateErr      error
}

func (stubManager) name() string                                        { return "pacman" }
func (stubManager) missing(context.Context, []string) ([]string, error) { return nil, nil }
func (stubManager) explicit(context.Context) ([]string, error)          { return nil, nil }
func (stubManager) install(context.Context, []string) error             { return nil }
func (s stubManager) updates(context.Context, bool) ([]string, error)   { return s.pending, nil }
func (s stubManager) rebootRequired(context.Context, []string) ([]string, error) {
	return s.rebootPackages, nil
}
func (s stubManager) update(context.Context) error { return s.updateErr }

func TestUpdateReportsRebootAfterSuccessfulApply(t *testing.T) {
	cases := map[string]struct {
		pm          stubManager
		wantResult  boot.Result
		wantWarning string
	}{
		"kernel_modules_updated": {
			pm: stubManager{
				pending:        []string{"linux", "git", "nvidia-open"},
				rebootPackages: []string{"linux", "nvidia-open"},
			},
			wantResult:  boot.ResultChange,
			wantWarning: "machine needs rebooting after updating linux, nvidia-open",
		},
		"ordinary_package_updated": {
			pm:         stubManager{pending: []string{"git"}},
			wantResult: boot.ResultChange,
		},
		"update_failed": {
			pm: stubManager{
				pending:        []string{"linux"},
				rebootPackages: []string{"linux"},
				updateErr:      errors.New("update failed"),
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := testutil.NewTask(t, "test")
			var m module
			m.addUpdateAction(h.Thread, tc.pm)
			if len(h.Actions) != 1 {
				t.Fatalf("actions = %d, want 1", len(h.Actions))
			}
			result, warnings, err := testutil.RunAction(t.Context(), h.Actions[0], false)
			if !errors.Is(err, tc.pm.updateErr) {
				t.Fatalf("update error = %v, want %v", err, tc.pm.updateErr)
			}
			if result != tc.wantResult {
				t.Fatalf("update result = %q, want %q", result, tc.wantResult)
			}
			if got := strings.Join(warnings, "\n"); got != tc.wantWarning {
				t.Fatalf("warning = %q, want %q", got, tc.wantWarning)
			}
		})
	}
}

func TestInstallSummary(t *testing.T) {
	testutil.Commands(t, map[string]string{
		"pacman": `#!/bin/sh
if [ "$1" = "-T" ]; then
    echo "vim"
    exit 127
fi
exit 0
`,
		"sudo": `#!/bin/sh
while [ "$1" = "-n" ] || [ "$1" = "--" ]; do
	shift
done
exec "$@"
`,
	})

	h := testutil.NewTask(t, "test")
	m := &module{
		rt:          &boot.Runtime{},
		managerName: "pacman",
	}
	pkgs := starlark.NewList([]starlark.Value{starlark.String("git"), starlark.String("vim")})
	action := h.EmitOne("pkg.install", m.install, starlark.Tuple{pkgs}, nil)
	if action.Summary != "install 2 packages with pacman" {
		t.Fatalf("Summary = %q, want %q", action.Summary, "install 2 packages with pacman")
	}
	if _, err := action.Apply(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if got := action.Describe(); got != "install packages with pacman: would install vim" {
		t.Fatalf("plan Describe() = %q", got)
	}
	if _, err := action.Apply(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if got := action.Describe(); got != "install packages with pacman: vim" {
		t.Fatalf("apply Describe() = %q", got)
	}
}

func TestPacmanUpdatesPreservesLock(t *testing.T) {
	rt, cache := newPacmanRuntime(t, map[string]string{
		"fakeroot": "#!/bin/sh\nshift; exec \"$@\"\n",
		"pacman":   "#!/bin/sh\n[ ! -e \"$BOOT_TEST_DBLOCK\" ] || exit 1\n",
	})
	dir := filepath.Join(cache, "boot", "pacman")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "db.lck")
	if err := os.WriteFile(path, []byte("in use"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BOOT_TEST_DBLOCK", path)
	if _, err := (pacmanManager{rt: rt}).updates(t.Context(), false); err == nil {
		t.Fatal("package update succeeded while pacman refused the lock")
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "in use" {
		t.Fatalf("existing pacman lock changed: %q, %v", b, err)
	}
}
