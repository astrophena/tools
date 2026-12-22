// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package internal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.starlark.net/starlark"
)

func testTask(id string, actions ...Action) *task {
	return &task{
		id:   id,
		name: id,
		run: starlark.NewBuiltin(id, func(thread *starlark.Thread, _ *starlark.Builtin, _ starlark.Tuple, _ []starlark.Tuple) (starlark.Value, error) {
			for _, action := range actions {
				AddAction(thread, action)
			}
			return starlark.None, nil
		}),
	}
}

func TestSortTasks(t *testing.T) {
	tasks := []*task{
		{id: "C", dependsOn: []string{"A"}},
		{id: "A"},
		{id: "B", dependsOn: []string{"A"}},
		{id: "D", dependsOn: []string{"B", "C"}},
	}

	sorted, err := sortTasks(tasks)
	if err != nil {
		t.Fatal(err)
	}

	// A must be first and D must be last; B and C can appear in either order.
	if sorted[0].id != "A" {
		t.Errorf("expected A to be first, got %s", sorted[0].id)
	}
	if sorted[3].id != "D" {
		t.Errorf("expected D to be last, got %s", sorted[3].id)
	}
}

func TestSelectedErrors(t *testing.T) {
	cases := map[string]struct {
		tasks     []*task
		selection Selection
		wantErr   string
	}{
		"unknown_task": {
			tasks:     []*task{{id: "known"}},
			selection: Selection{Only: []string{"missing"}},
			wantErr:   "unknown task id(s): missing",
		},
		"empty_selection": {
			tasks:     []*task{{id: "known", tags: []string{"one"}}},
			selection: Selection{Tags: []string{"missing"}},
			wantErr:   "no tasks selected",
		},
		"incomplete_dependencies": {
			tasks: []*task{
				{id: "setup", tags: []string{"base"}},
				{id: "apps", tags: []string{"apps"}, dependsOn: []string{"setup"}},
			},
			selection: Selection{Only: []string{"apps"}},
			wantErr:   "selected task dependencies are incomplete: apps depends on unselected task(s): setup",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			engine := &Engine{tasks: tc.tasks}
			_, err := engine.selected(tc.selection)
			if err == nil || err.Error() != tc.wantErr {
				t.Fatalf("error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestDynamicActionDescription(t *testing.T) {
	t.Run("plan", func(t *testing.T) {
		summary := "check packages"
		engine := &Engine{
			tasks: []*task{
				testTask("packages", Action{
					Summary:  "check packages",
					Describe: func() string { return summary },
					Apply: func(context.Context, bool) (Result, error) {
						summary = "check packages: would update linux, git"
						return ResultChange, nil
					},
				}),
			},
		}
		var out bytes.Buffer
		if err := engine.Run(t.Context(), &out, Selection{}, RunOptions{DryRun: true}); err != nil {
			t.Fatal(err)
		}
		assertContains(t, out.String(), "packages: check packages: would update linux, git", "plan output")
	})

	t.Run("json", func(t *testing.T) {
		summary := "check packages"
		engine := &Engine{
			tasks: []*task{
				testTask("packages", Action{
					Summary:  "check packages",
					Describe: func() string { return summary },
					Apply: func(ctx context.Context, _ bool) (Result, error) {
						summary = "reboot will be required after updating linux"
						Warn(ctx, summary)
						return ResultSkip, nil
					},
				}),
			},
		}
		var out bytes.Buffer
		if err := engine.Run(t.Context(), &out, Selection{}, RunOptions{DryRun: true, JSON: true}); err != nil {
			t.Fatal(err)
		}
		var report jsonRun
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		if got, want := report.Actions[0].Summary, "reboot will be required after updating linux"; got != want {
			t.Fatalf("summary = %q, want %q", got, want)
		}
		if report.Summary.Warnings != 1 || report.Warnings[0].Message != "reboot will be required after updating linux" {
			t.Fatalf("warnings = %+v, want 1 matching warning", report.Warnings)
		}
	})
}

func TestFailFastStopsBeforeStartingLaterTasks(t *testing.T) {
	cases := map[string]struct {
		opts RunOptions
	}{
		"apply":         {opts: RunOptions{Concurrency: 1}},
		"plan":          {opts: RunOptions{DryRun: true}},
		"verbose_apply": {opts: RunOptions{Verbose: true}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var ranSecond bool
			first := testTask("first", Action{
				Summary: "fail",
				Apply:   func(context.Context, bool) (Result, error) { return "", errors.New("boom") },
			})
			second := testTask("second", Action{
				Summary: "must not run",
				Apply: func(context.Context, bool) (Result, error) {
					ranSecond = true
					return ResultSkip, nil
				},
			})
			tc.opts.FailFast = true
			var out bytes.Buffer
			if err := (&Engine{tasks: []*task{first, second}}).Run(t.Context(), &out, Selection{}, tc.opts); err == nil {
				t.Fatal("Run succeeded, want failure")
			}
			if ranSecond {
				t.Fatal("second task action ran after action failure")
			}
		})
	}
}

func TestApplySkipsDependentTaskAfterDependencyFailure(t *testing.T) {
	var ranDependent bool
	setup := testTask("setup", Action{
		Summary: "fail",
		Apply:   func(context.Context, bool) (Result, error) { return "", errors.New("boom") },
	})
	apps := testTask("apps", Action{
		Summary: "must not run",
		Apply: func(context.Context, bool) (Result, error) {
			ranDependent = true
			return ResultSkip, nil
		},
	})
	apps.dependsOn = []string{"setup"}

	var out bytes.Buffer
	if err := (&Engine{tasks: []*task{setup, apps}}).Run(t.Context(), &out, Selection{}, RunOptions{Concurrency: 2}); err == nil {
		t.Fatal("Run succeeded, want failure")
	}
	if ranDependent {
		t.Fatal("dependent task ran after dependency failure")
	}
	assertContains(t, out.String(), " · \x1b[31m2 failures\x1b[0m\n", "failure count")
	assertContains(t, out.String(), "dependency setup failed", "failure output")
}

func TestApplyFailFastPreservesContinueOnError(t *testing.T) {
	var ranSecond bool
	first := testTask("first", Action{
		Summary: "fail",
		Apply:   func(context.Context, bool) (Result, error) { return "", errors.New("boom") },
	})
	first.continueOnError = true
	second := testTask("second", Action{
		Summary: "ok",
		Apply: func(context.Context, bool) (Result, error) {
			ranSecond = true
			return ResultSkip, nil
		},
	})

	var out bytes.Buffer
	if err := (&Engine{tasks: []*task{first, second}}).Run(t.Context(), &out, Selection{}, RunOptions{
		FailFast:    true,
		Concurrency: 1,
	}); err == nil {
		t.Fatal("Run succeeded, want failure report")
	}
	if !ranSecond {
		t.Fatal("second task did not run after continuable failure")
	}
	assertContains(t, out.String(), "1 failure", "output")
}

func TestApplyInteractiveErrorDoesNotRunTask(t *testing.T) {
	var (
		prompts                               int
		ranTask, ranDependent, ranIndependent bool
	)
	mark := func(ran *bool) Action {
		return Action{
			Apply: func(context.Context, bool) (Result, error) {
				*ran = true
				return ResultChange, nil
			},
		}
	}
	guarded := testTask("guarded", Action{
		Summary:     "check news",
		Interactive: true,
		Apply: func(context.Context, bool) (Result, error) {
			prompts++
			return "", errors.New("feed unavailable")
		},
	}, mark(&ranTask))
	guarded.continueOnError = true

	dependent := testTask("dependent", mark(&ranDependent))
	dependent.dependsOn = []string{guarded.id}
	dependent.continueOnError = true
	independent := testTask("independent", mark(&ranIndependent))

	engine := &Engine{tasks: []*task{guarded, dependent, independent}}
	var out bytes.Buffer
	if err := engine.Run(t.Context(), &out, Selection{}, RunOptions{
		Interactive: true,
		FailFast:    true,
		JSON:        true,
	}); err == nil {
		t.Fatal("Run succeeded, want interactive action failure")
	}
	if prompts != 1 || ranTask || ranDependent || !ranIndependent {
		t.Fatalf("prompts = %d, ran guarded = %t, dependent = %t, independent = %t",
			prompts, ranTask, ranDependent, ranIndependent)
	}
	assertContains(t, out.String(), "feed unavailable", "JSON report")
	assertContains(t, out.String(), "dependency guarded failed", "JSON report")
}

func TestResultStop(t *testing.T) {
	cases := map[string]struct {
		opts       RunOptions
		wantSecond bool
	}{
		"apply_stops": {opts: RunOptions{Concurrency: 1}, wantSecond: false},
		"plan_keeps":  {opts: RunOptions{DryRun: true}, wantSecond: true},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var ranSecond bool
			engine := &Engine{
				tasks: []*task{
					testTask("first",
						Action{
							Summary: "stop",
							Apply:   func(context.Context, bool) (Result, error) { return ResultStop, nil },
						},
						Action{
							Summary: "second",
							Apply: func(context.Context, bool) (Result, error) {
								ranSecond = true
								return ResultChange, nil
							},
						},
					),
				},
			}

			var out bytes.Buffer
			if err := engine.Run(t.Context(), &out, Selection{}, tc.opts); err != nil {
				t.Fatal(err)
			}
			if ranSecond != tc.wantSecond {
				t.Fatalf("ranSecond = %t, want %t", ranSecond, tc.wantSecond)
			}
		})
	}
}

func TestPrepareSudo(t *testing.T) {
	t.Setenv("TERMUX_VERSION", "")
	t.Setenv("PREFIX", "")

	if os.Geteuid() == 0 {
		t.Skip("sudo is not needed when running as root")
	}
	runs := []taskRun{
		{
			task: &task{
				id:           "root_task",
				name:         "Root task",
				requiresSudo: true,
			},
			status: taskPending,
		},
		{
			task: &task{
				id:           "setup_etc",
				name:         "Install /etc files",
				requiresSudo: true,
			},
			status: taskPending,
			prepared: []Action{
				{
					Summary:      "sync tree /home/alice/prefs/etc to /etc (owner root:root)",
					RequiresSudo: true,
				},
			},
		},
	}

	t.Run("cached_credentials_stay_quiet", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "sudo-ran")
		writeFakeSudo(t, "#!/bin/sh\ntouch "+marker+"\n")

		engine := &Engine{Runtime: &Runtime{Home: "/home/alice", Interactive: true}}
		var out bytes.Buffer
		stop, err := engine.prepareSudo(t.Context(), &out, runs)
		if err != nil {
			t.Fatal(err)
		}
		stop()
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("sudo was not called: %v", err)
		}
		if out.Len() != 0 {
			t.Fatalf("cached sudo wrote unexpected output:\n%s", out.String())
		}
	})

	t.Run("interactive_prompt_groups_by_task", func(t *testing.T) {
		writeFakeSudo(t, `#!/bin/sh
case "$*" in
"-n -v") exit 1 ;;
"-v") exit 0 ;;
*) exit 2 ;;
esac
`)
		engine := &Engine{Runtime: &Runtime{
			Home:        "/home/alice",
			Interactive: true,
			Stdin:       strings.NewReader("password\n"),
		}}
		var out bytes.Buffer
		stop, err := engine.prepareSudo(t.Context(), &out, runs)
		if err != nil {
			t.Fatal(err)
		}
		stop()
		want := strings.Join([]string{
			"=== [!] Sudo required ===",
			"  * Root task (root_task)",
			"  * Install /etc files (setup_etc)",
			"    - sync tree ~/prefs/etc to /etc (owner root:root)",
			"=========================",
		}, "\n")
		assertContains(t, out.String(), want, "sudo prompt")
	})
}

func TestAuthenticateSudo(t *testing.T) {
	cases := map[string]struct {
		script      string
		interactive bool
		stdin       string
		prompt      string
		wantCalls   string
		wantOut     string
		wantErr     string
	}{
		"cached": {
			script: `#!/bin/sh
printf '%s\n' "$*" >> "$SUDO_LOG"
case "$*" in
"-n -v") exit 0 ;;
*) exit 2 ;;
esac
`,
			interactive: true,
			prompt:      "=== [!] Sudo required ===\n",
			wantCalls:   "-n -v",
		},
		"interactive_fallback": {
			script: `#!/bin/sh
printf '%s\n' "$*" >> "$SUDO_LOG"
case "$*" in
"-n -v") printf 'sudo: a password is required\n' >&2; exit 1 ;;
"-v") printf '[sudo] password for test:' >&2; exit 0 ;;
*) exit 2 ;;
esac
`,
			interactive: true,
			stdin:       "password\n",
			prompt:      "=== [!] Sudo required ===\n",
			wantCalls:   "-n -v\n-v",
			wantOut:     "=== [!] Sudo required ===\n[sudo] password for test:\n",
		},
		"non_interactive_failure": {
			script: `#!/bin/sh
printf '%s\n' "$*" >> "$SUDO_LOG"
case "$*" in
"-n -v") printf 'sudo: a password is required\n' >&2; exit 1 ;;
*) exit 2 ;;
esac
`,
			prompt:    "=== [!] Sudo required ===\n",
			wantCalls: "-n -v",
			wantErr:   "sudo: a password is required",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "sudo.log")
			t.Setenv("SUDO_LOG", log)
			writeFakeSudo(t, tc.script)

			rt := &Runtime{
				Interactive: tc.interactive,
			}
			if tc.stdin != "" {
				rt.Stdin = strings.NewReader(tc.stdin)
			}
			var out bytes.Buffer
			err := authenticateSudo(t.Context(), rt, &out, tc.prompt)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want %q", err, tc.wantErr)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if tc.wantOut != "" {
				assertContains(t, out.String(), tc.wantOut, "sudo output")
			} else if out.Len() != 0 {
				t.Fatalf("output = %q, want none", out.String())
			}
			if got := strings.TrimSpace(readFile(t, log)); got != tc.wantCalls {
				t.Fatalf("sudo calls = %q, want %q", got, tc.wantCalls)
			}
		})
	}
}

func TestRunPlanDoesNotPromptForSudo(t *testing.T) {
	t.Setenv("TERMUX_VERSION", "")
	t.Setenv("PREFIX", "")

	if os.Geteuid() == 0 {
		t.Skip("sudo is not needed when running as root")
	}
	marker := filepath.Join(t.TempDir(), "sudo-ran")
	writeFakeSudo(t, "#!/bin/sh\ntouch "+marker+"\n")

	sudoTask := func(id, summary string) *task {
		return testTask(id, Action{
			Summary:      summary,
			RequiresSudo: true,
			Apply:        func(context.Context, bool) (Result, error) { return ResultSkip, nil },
		})
	}
	engine := &Engine{
		Runtime: &Runtime{},
		tasks:   []*task{sudoTask("first", "first action"), sudoTask("second", "second action")},
	}

	var out bytes.Buffer
	if err := engine.Run(t.Context(), &out, Selection{}, RunOptions{DryRun: true, Verbose: true}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "Sudo required") {
		t.Fatalf("plan prompted for sudo:\n%s", out.String())
	}
	if _, err := os.Stat(marker); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("sudo ran during plan: %v", err)
	}
}

func writeFakeSudo(t *testing.T, script string) {
	t.Helper()

	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "sudo"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func readFile(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestVerbosePrintsSkippedActions(t *testing.T) {
	cases := map[string]RunOptions{
		"plan":  {DryRun: true, Verbose: true},
		"apply": {Verbose: true},
	}
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			engine := &Engine{
				tasks: []*task{
					testTask("noop", Action{
						Summary: "already current",
						Apply:   func(context.Context, bool) (Result, error) { return ResultSkip, nil },
					}),
				},
			}
			var out bytes.Buffer
			if err := engine.Run(t.Context(), &out, Selection{}, opts); err != nil {
				t.Fatal(err)
			}
			assertContains(t, out.String(), "skip noop: already current", "verbose output")
		})
	}
}

func TestApplyReportsWarningsAfterProgress(t *testing.T) {
	var out bytes.Buffer
	engine := &Engine{
		Runtime: &Runtime{},
		tasks: []*task{
			testTask("packages", Action{
				Summary: "check packages",
				Apply: func(ctx context.Context, _ bool) (Result, error) {
					Warn(ctx, "orphaned packages found:\n  - oldlib")
					Warn(ctx, "reboot required")
					return ResultSkip, nil
				},
			}),
		},
	}

	if err := engine.Run(t.Context(), &out, Selection{}, RunOptions{
		Concurrency: 2,
		Interactive: true,
		Color:       true,
	}); err != nil {
		t.Fatal(err)
	}
	want := "\n1 task · \x1b[32m0 changed\x1b[0m · 1 skipped · \x1b[33m2 warnings\x1b[0m\n" +
		"\x1b[33mWarnings\x1b[0m\n" +
		`  packages · check packages
    orphaned packages found:
      - oldlib
    reboot required
`
	assertContains(t, out.String(), want, "report")
}

func TestApplyProgressTitleReportsRunningAction(t *testing.T) {
	const (
		slowTitle   = "update slow"
		slowSummary = "update program: /some/path/to/slow --with-a-long-flag"
	)
	slowStarted := make(chan struct{})
	fastReported := make(chan struct{})
	out := &notifyingBuffer{
		done: fastReported,
		match: func(output string) bool {
			return renderContains(output, slowTitle, "1/2")
		},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	slow := testTask("slow", Action{
		Title:   slowTitle,
		Summary: slowSummary,
		Apply: func(ctx context.Context, _ bool) (Result, error) {
			close(slowStarted)
			select {
			case <-fastReported:
				return ResultSkip, nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		},
	})
	fast := testTask("fast", Action{
		Summary: "finish quickly",
		Apply: func(ctx context.Context, _ bool) (Result, error) {
			select {
			case <-slowStarted:
				return ResultSkip, nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		},
	})
	engine := &Engine{tasks: []*task{slow, fast}}

	if err := engine.Run(ctx, out, Selection{}, RunOptions{
		Concurrency: 2,
		Interactive: true,
	}); err != nil {
		t.Fatalf("apply: %v\n%s", err, out.String())
	}
	got := out.String()
	if !renderContains(got, "(+1)", "0/2") {
		t.Fatalf("progress did not report the overlapping actions:\n%s", got)
	}
	if strings.Contains(got, "update program:") {
		t.Fatalf("progress displayed the full action summary:\n%s", got)
	}
	if renderContains(got, "finish quickly", "1/2") || renderContains(got, slowTitle, "2/2") {
		t.Fatalf("progress displayed a completed action:\n%s", got)
	}
}

func TestFailureReportLogsLongOutput(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	var out bytes.Buffer
	long := "command failed\n" + strings.Repeat("command output\n", 9) + "last line"
	printFailure(&out, "packages", "install packages", errors.New(long))
	printFailure(&out, "repos", "", errors.New("dependency failed"))

	got := out.String()
	assertContains(t, got, "  packages · install packages\n    command failed\n", "failure")
	assertContains(t, got, "  repos\n    dependency failed\n", "failure")
	if strings.Contains(got, "last line") {
		t.Fatalf("failure showed full output:\n%s", got)
	}
	logs, err := filepath.Glob(filepath.Join(dir, "boot-error-*.log"))
	if err != nil || len(logs) != 1 {
		t.Fatalf("logs = %v, err = %v, want one log", logs, err)
	}
	assertContains(t, got, "    log: "+logs[0]+"\n", "failure")
	if got := readFile(t, logs[0]); got != "packages · install packages\n"+long+"\n" {
		t.Fatalf("unexpected log contents:\n%s", got)
	}
}

func TestApplyInterrupted(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	interrupt := Action{
		Summary: "interrupt",
		Apply: func(context.Context, bool) (Result, error) {
			cancel()
			return "", errors.New("signal: interrupt\n" + strings.Repeat("command output\n", 10))
		},
	}
	var laterRuns int
	later := Action{
		Summary: "later",
		Apply: func(context.Context, bool) (Result, error) {
			laterRuns++
			return ResultChange, nil
		},
	}
	engine := &Engine{
		tasks: []*task{
			testTask("first", interrupt, later),
			testTask("second", later),
		},
	}
	var out bytes.Buffer
	if err := engine.Run(ctx, &out, Selection{}, RunOptions{Interactive: true}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run returned %v, want context.Canceled", err)
	}
	if laterRuns != 0 {
		t.Fatalf("ran %d actions after cancellation", laterRuns)
	}
	if strings.Contains(out.String(), "Failures") || strings.Contains(out.String(), "command output") {
		t.Fatalf("interrupted run printed a failure report:\n%s", &out)
	}
	logs, err := filepath.Glob(filepath.Join(dir, "boot-error-*.log"))
	if err != nil || len(logs) != 0 {
		t.Fatalf("logs = %v, err = %v, want no logs", logs, err)
	}
}

type notifyingBuffer struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	done  chan struct{}
	once  sync.Once
	match func(string) bool
}

func (b *notifyingBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	n, err := b.buf.Write(p)
	output := b.buf.String()
	b.mu.Unlock()

	if b.match != nil && b.match(output) {
		b.once.Do(func() { close(b.done) })
	}
	return n, err
}

func (b *notifyingBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func renderContains(output, title, progress string) bool {
	for render := range strings.SplitSeq(output, "\r") {
		if strings.Contains(render, title) && strings.Contains(render, progress) {
			return true
		}
	}
	return false
}

func assertContains(t *testing.T, got, want, name string) {
	t.Helper()

	if !strings.Contains(got, want) {
		t.Fatalf("%s did not include %q:\n%s", name, want, got)
	}
}

func TestApplyUsesGlobalConcurrentActionLimit(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var (
		running    atomic.Int32
		maxRunning atomic.Int32
	)
	entered := make(chan struct{}, 4)
	release := make(chan struct{})

	makeAction := func() Action {
		return Action{
			Summary:    "clone",
			Concurrent: true,
			Apply: func(ctx context.Context, _ bool) (Result, error) {
				current := running.Add(1)
				for {
					prev := maxRunning.Load()
					if current <= prev || maxRunning.CompareAndSwap(prev, current) {
						break
					}
				}
				entered <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
					running.Add(-1)
					return "", ctx.Err()
				}
				running.Add(-1)
				return ResultSkip, nil
			},
		}
	}

	engine := &Engine{
		tasks: []*task{
			testTask("repos-a", makeAction(), makeAction()),
			testTask("repos-b", makeAction(), makeAction()),
		},
	}

	go func() {
		// Wait for two actions to overlap, then release all four one by one.
		<-entered
		<-entered
		for range 4 {
			release <- struct{}{}
		}
	}()

	var out bytes.Buffer
	if err := engine.Run(ctx, &out, Selection{}, RunOptions{Concurrency: 2}); err != nil {
		t.Fatal(err)
	}
	if got := maxRunning.Load(); got != 2 {
		t.Fatalf("max concurrent actions = %d, want 2", got)
	}
}

func TestApplyStopsAfterConcurrentStopResult(t *testing.T) {
	var ranAfterStop atomic.Bool
	engine := &Engine{
		tasks: []*task{
			testTask("repos",
				Action{
					Summary:    "stop",
					Concurrent: true,
					Apply:      func(context.Context, bool) (Result, error) { return ResultStop, nil },
				},
				Action{
					Summary:    "skip",
					Concurrent: true,
					Apply:      func(context.Context, bool) (Result, error) { return ResultSkip, nil },
				},
				Action{
					Summary: "must not run",
					Apply: func(context.Context, bool) (Result, error) {
						ranAfterStop.Store(true)
						return ResultSkip, nil
					},
				},
			),
		},
	}

	var out bytes.Buffer
	if err := engine.Run(t.Context(), &out, Selection{}, RunOptions{Concurrency: 2}); err != nil {
		t.Fatal(err)
	}
	if ranAfterStop.Load() {
		t.Fatal("action after concurrent ResultStop ran")
	}
}

func TestApplyRunsConcurrentActionsInParallel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	bothStarted := make(chan struct{})
	var (
		started atomic.Int32
		once    sync.Once
	)
	action := Action{
		Summary:    "clone",
		Concurrent: true,
		Apply: func(ctx context.Context, _ bool) (Result, error) {
			if started.Add(1) == 2 {
				once.Do(func() { close(bothStarted) })
			}
			select {
			case <-bothStarted:
				return ResultSkip, nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		},
	}
	engine := &Engine{tasks: []*task{testTask("repos", action, action)}}

	var out bytes.Buffer
	if err := engine.Run(ctx, &out, Selection{}, RunOptions{Concurrency: 2}); err != nil {
		t.Fatal(err)
	}
}

func TestRunModesUseConfiguredConcurrency(t *testing.T) {
	cases := map[string]RunOptions{
		"json":    {Concurrency: 2, JSON: true},
		"plan":    {Concurrency: 2, DryRun: true},
		"verbose": {Concurrency: 2, Verbose: true},
	}
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			bothStarted := make(chan struct{})
			var (
				started atomic.Int32
				once    sync.Once
			)
			waitForPeer := Action{
				Summary: "wait for peer",
				Apply: func(ctx context.Context, _ bool) (Result, error) {
					if started.Add(1) == 2 {
						once.Do(func() { close(bothStarted) })
					}
					select {
					case <-bothStarted:
						return ResultSkip, nil
					case <-ctx.Done():
						return "", ctx.Err()
					}
				},
			}
			engine := &Engine{tasks: []*task{testTask("first", waitForPeer), testTask("second", waitForPeer)}}

			var out bytes.Buffer
			if err := engine.Run(ctx, &out, Selection{}, opts); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDeferredPromptsShareTerminal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{}, 2)
		answer := make(chan struct{})
		prompt := Action{Interactive: true, Apply: func(context.Context, bool) (Result, error) {
			started <- struct{}{}
			<-answer
			return ResultSkip, nil
		}}
		first := Action{Apply: func(context.Context, bool) (Result, error) { return ResultSkip, nil }}
		e := &Engine{tasks: []*task{testTask("a", first, prompt), testTask("b", first, prompt)}}
		done := make(chan error, 1)
		go func() {
			done <- e.Run(t.Context(), new(bytes.Buffer), Selection{}, RunOptions{Concurrency: 2, Interactive: true})
		}()
		<-started
		synctest.Wait()
		select {
		case <-started:
			// Let both tasks finish before failing the test.
			close(answer)
			<-done
			t.Fatal("second prompt opened before the first answer")
		default:
		}
		answer <- struct{}{}
		<-started
		close(answer)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestDeferredPromptStopsConcurrentBatch(t *testing.T) {
	var after atomic.Bool
	before := Action{Apply: func(context.Context, bool) (Result, error) { return ResultSkip, nil }}
	prompt := Action{Interactive: true, Concurrent: true, Apply: func(context.Context, bool) (Result, error) { return ResultStop, nil }}
	later := Action{Concurrent: true, Apply: func(context.Context, bool) (Result, error) { after.Store(true); return ResultChange, nil }}
	e := &Engine{tasks: []*task{testTask("gate", before, prompt, later)}}
	if err := e.Run(t.Context(), new(bytes.Buffer), Selection{}, RunOptions{Concurrency: 2, Interactive: true}); err != nil {
		t.Fatal(err)
	}
	if after.Load() {
		t.Fatal("action after a declined prompt ran in the same batch")
	}
}
