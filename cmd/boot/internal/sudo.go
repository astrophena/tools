// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package internal

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const sudoKeepaliveInterval = time.Minute

// prepareSudo authenticates before execution so prompts stay out of parallel output.
// It returns a stop function that halts the credential keepalive loop.
func (e *Engine) prepareSudo(ctx context.Context, w io.Writer, runs []taskRun) (func(), error) {
	if e.Runtime == nil || !e.Runtime.NeedsSudo() {
		return func() {}, nil
	}
	groups := sudoGroups(e.Runtime, runs)
	if len(groups) == 0 {
		return func() {}, nil
	}
	if w == nil {
		w = io.Discard
	}
	prompt := formatSudoPrompt(groups, e.Runtime.Color)
	if err := authenticateSudo(ctx, e.Runtime, w, prompt); err != nil {
		return func() {}, err
	}
	return startSudoKeepalive(ctx), nil
}

func startSudoKeepalive(parent context.Context) func() {
	ctx, cancel := context.WithCancel(parent)
	var wg sync.WaitGroup
	wg.Go(func() {
		ticker := time.NewTicker(sudoKeepaliveInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_ = exec.CommandContext(ctx, "sudo", "-n", "-v").Run()
			}
		}
	})
	return func() {
		cancel()
		wg.Wait()
	}
}

func authenticateSudo(ctx context.Context, rt *Runtime, w io.Writer, prompt string) error {
	out, err := exec.CommandContext(ctx, "sudo", "-n", "-v").CombinedOutput()
	if err == nil {
		return nil
	}
	if !rt.Interactive {
		return sudoAuthError(err, out)
	}
	if prompt != "" {
		io.WriteString(w, prompt)
	}

	out, err = runInteractiveSudo(ctx, rt.Stdin, w)
	if err != nil {
		return sudoAuthError(err, out)
	}
	return nil
}

func runInteractiveSudo(ctx context.Context, in io.Reader, w io.Writer) ([]byte, error) {
	if in == nil {
		in = os.Stdin
	}
	var buf bytes.Buffer
	out := io.MultiWriter(w, &buf)
	cmd := exec.CommandContext(ctx, "sudo", "-v")
	cmd.Stdin = in
	cmd.Stdout = out
	cmd.Stderr = out
	err := cmd.Run()
	b := buf.Bytes()
	if len(b) == 0 || b[len(b)-1] != '\n' {
		fmt.Fprintln(w)
	}
	return b, err
}

func sudoAuthError(err error, out []byte) error {
	msg := strings.TrimSpace(string(out))
	if msg == "" {
		return fmt.Errorf("sudo authentication failed: %w", err)
	}
	return fmt.Errorf("sudo authentication failed: %w:\n%s", err, msg)
}

type sudoGroup struct {
	taskID   string
	taskName string
	actions  []string
}

// sudoGroups collects sudo-requiring tasks and their action summaries.
func sudoGroups(rt *Runtime, runs []taskRun) []sudoGroup {
	var groups []sudoGroup
	for i := range runs {
		r := &runs[i]
		if r.status != taskPending {
			continue
		}
		var actions []string
		for _, action := range r.prepared {
			if action.RequiresSudo {
				actions = append(actions, shortenHome(rt, action.Summary))
			}
		}
		if len(actions) > 0 || r.task.requiresSudo {
			groups = append(groups, sudoGroup{
				taskID:   r.task.id,
				taskName: r.task.name,
				actions:  actions,
			})
		}
	}
	return groups
}

func formatSudoPrompt(groups []sudoGroup, color bool) string {
	p := printer{color: color}
	const header = "=== [!] Sudo required ==="
	rule := strings.Repeat("=", len(header))

	var buf strings.Builder
	fmt.Fprintln(&buf, p.paint(header, colorBoldYellow))
	for _, g := range groups {
		fmt.Fprintf(&buf, "%s%s\n", p.paint("  * ", colorYellow), formatSudoTask(p, g))
		for _, action := range g.actions {
			fmt.Fprintf(&buf, "    - %s\n", action)
		}
	}
	fmt.Fprintln(&buf, p.paint(rule, colorBoldYellow))
	return buf.String()
}

func formatSudoTask(p printer, g sudoGroup) string {
	if g.taskName == "" || g.taskName == g.taskID {
		return p.paint(g.taskID, colorBold)
	}
	return p.paint(g.taskName, colorBold) + " " + p.paint("("+g.taskID+")", colorDim)
}

func shortenHome(rt *Runtime, s string) string {
	if rt == nil || rt.Home == "" {
		return s
	}
	home := strings.TrimRight(rt.Home, "/")
	if home == "" {
		return s
	}
	return strings.ReplaceAll(s, home+"/", "~/")
}
