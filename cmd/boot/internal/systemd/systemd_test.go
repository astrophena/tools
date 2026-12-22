// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package systemd

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	boot "go.astrophena.name/tools/cmd/boot/internal"
	"go.astrophena.name/tools/cmd/boot/internal/testutil"

	"go.starlark.net/starlark"
)

func TestSystemUnitPlanChecksWithoutSudo(t *testing.T) {
	t.Setenv("TERMUX_VERSION", "")
	t.Setenv("PREFIX", "")

	if os.Geteuid() == 0 {
		t.Skip("sudo is not needed when running as root")
	}
	marker := filepath.Join(t.TempDir(), "sudo-ran")
	testutil.Commands(t, map[string]string{
		"sudo":      "#!/bin/sh\ntouch " + marker + "\n",
		"systemctl": "#!/bin/sh\necho enabled\n",
	})
	h := testutil.NewTask(t, "test")
	m := &module{
		rt: &boot.Runtime{},
	}
	action := h.EmitOne("systemd.system_unit", m.systemUnit, nil, []starlark.Tuple{
		{starlark.String("name"), starlark.String("sshd.service")},
		{starlark.String("enabled"), starlark.True},
	})
	result, err := action.Apply(t.Context(), true)
	if err != nil || result != boot.ResultSkip {
		t.Fatalf("plan = %s, %v; want skip", result, err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("sudo was invoked: %v", err)
	}
}

func TestSystemctlQuietReturnsUnexpectedExitErrors(t *testing.T) {
	testutil.Commands(t, map[string]string{
		"systemctl": "#!/bin/sh\necho 'Failed to connect to bus' >&2\nexit 1\n",
	})
	ok, err := systemctlQuiet(t.Context(), &boot.Runtime{}, true, "is-active", "demo.service")
	if err == nil {
		t.Fatalf("systemctlQuiet = %v, nil; want error", ok)
	}
	if !strings.Contains(err.Error(), "Failed to connect to bus") {
		t.Fatalf("error = %v, want bus failure output", err)
	}
}

func TestUserUnit(t *testing.T) {
	cases := map[string]struct {
		needReload string
		dryRun     bool
		want       boot.Result
		wantReload bool
	}{
		"changes_when_reload_needed": {
			needReload: "yes",
			want:       boot.ResultChange,
			wantReload: true,
		},
		"skips_when_current": {
			needReload: "no",
			dryRun:     true,
			want:       boot.ResultSkip,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "systemctl.log")
			testutil.Commands(t, map[string]string{
				"systemctl": `#!/bin/sh
echo "$@" >> "` + log + `"
case "$*" in
"--user show --property=NeedDaemonReload --value -- periodic.timer") echo ` + tc.needReload + `; exit 0 ;;
"--user is-enabled -- periodic.timer") echo enabled; exit 0 ;;
"--user is-active -- periodic.timer") echo active; exit 0 ;;
"--user daemon-reload"|"--user enable --now -- periodic.timer") exit 0 ;;
*) exit 1 ;;
esac
`,
			})

			h := testutil.NewTask(t, "test")
			m := &module{}
			action := h.EmitOne("systemd.user_unit", m.userUnit, nil, []starlark.Tuple{
				{starlark.String("name"), starlark.String("periodic.timer")},
				{starlark.String("enabled"), starlark.True},
				{starlark.String("started"), starlark.True},
				{starlark.String("daemon_reload"), starlark.True},
			})
			got, err := action.Apply(t.Context(), tc.dryRun)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("result = %s, want %s", got, tc.want)
			}
			output, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			mutated := strings.Contains(string(output), "--user daemon-reload") || strings.Contains(string(output), "--user enable --now")
			if mutated != tc.wantReload {
				t.Fatalf("mutating call = %v, want %v:\n%s", mutated, tc.wantReload, output)
			}
		})
	}
}

func TestUserUnitStartWithoutEnable(t *testing.T) {
	log := filepath.Join(t.TempDir(), "systemctl.log")
	testutil.Commands(t, map[string]string{
		"systemctl": `#!/bin/sh
echo "$@" >> "` + log + `"
case "$*" in
"--user is-active -- oneshot.service") echo inactive; exit 3 ;;
"--user start -- oneshot.service") exit 0 ;;
*) exit 1 ;;
esac
`,
	})

	h := testutil.NewTask(t, "test")
	m := &module{}
	action := h.EmitOne("systemd.user_unit", m.userUnit, nil, []starlark.Tuple{
		{starlark.String("name"), starlark.String("oneshot.service")},
		{starlark.String("enabled"), starlark.False},
		{starlark.String("started"), starlark.True},
	})
	got, err := action.Apply(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	if got != boot.ResultChange {
		t.Fatalf("result = %s, want %s", got, boot.ResultChange)
	}
	output, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(output), "enable") {
		t.Fatalf("unexpected enable call:\n%s", output)
	}
	if !strings.Contains(string(output), "--user start -- oneshot.service") {
		t.Fatalf("missing start call:\n%s", output)
	}
}
